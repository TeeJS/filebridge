// Package smbsource reads folders on Windows and Samba shares. It has no call that
// changes anything there.
package smbsource

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/uncpath"
)

// Login is how FileBridge signs in to a server. User may be DOMAIN\name.
type Login struct {
	User, Password string
	Guest          bool
}

// entry is what a share says about a file or folder.
type entry struct {
	Name     string
	Size     int64
	Modified time.Time
	Folder   bool
	Link     bool // a link, a junction or something else that is not plain data
	System   bool // marked by Windows as its own
}

// share is one connected share. Errors are *drive.Error or the context's own.
type share interface {
	Stat(ctx context.Context, name string) (entry, error)
	List(ctx context.Context, name string) ([]entry, error)
	Open(ctx context.Context, name string) (file, error)
	Close()
}
type file interface {
	io.ReadCloser
	Stat() (entry, error)
}

// Client implements drive.Source for one preview or run. Close it afterwards.
type Client struct {
	// Login finds the saved sign-in for a server.
	Login func(ctx context.Context, server string) (Login, error)
	// Refused is told when a server no longer accepts its saved sign-in.
	Refused func(ctx context.Context, server string)

	connect      func(ctx context.Context, server, name string, login Login) (share, error)
	mu           sync.Mutex
	open         share
	server, name string
}

const (
	connectLimit = 45 * time.Second
	listLimit    = 5 * time.Minute
	stallLimit   = 2 * time.Minute
)

// split takes an item's ID apart. Names come from the server, so unlike a job's own
// address they may hold characters that Windows would not allow.
func split(id string) (server, name, folder string, err error) {
	parts := strings.SplitN(strings.TrimPrefix(id, `\\`), `\`, 3)
	if !strings.HasPrefix(id, `\\`) || len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", errors.New("invalid network folder address")
	}
	if len(parts) == 3 {
		folder = parts[2]
	}
	if folder == "" {
		folder = "."
	}
	return parts[0], parts[1], folder, nil
}

func (c *Client) reach(ctx context.Context, server, name string) (share, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open != nil && c.server == server && c.name == name {
		return c.open, nil
	}
	c.drop()
	login, err := c.Login(ctx, server)
	if err != nil {
		return nil, err
	}
	connect := c.connect
	if connect == nil {
		connect = dial
	}
	bounded, cancel := context.WithTimeout(ctx, connectLimit)
	defer cancel()
	opened, err := connect(bounded, server, name, login)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var known *drive.Error
		if errors.As(err, &known) && known.Code == "needs_login" && c.Refused != nil {
			c.Refused(context.WithoutCancel(ctx), server)
		}
		return nil, err
	}
	c.open, c.server, c.name = opened, server, name
	return opened, nil
}

func (c *Client) drop() {
	if c.open != nil {
		c.open.Close()
		c.open = nil
	}
}

// Close ends the connection, if there is one.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop()
	return nil
}

// use runs one request. A lost connection is dropped, and one that had been idle is
// replaced once, since servers close those on their own.
func (c *Client) use(ctx context.Context, server, name string, request func(share) error) error {
	for attempt := 0; ; attempt++ {
		c.mu.Lock()
		reused := c.open != nil
		c.mu.Unlock()
		connected, err := c.reach(ctx, server, name)
		if err != nil {
			return err
		}
		err = request(connected)
		if err == nil || ctx.Err() != nil {
			return err
		}
		var known *drive.Error
		if errors.As(err, &known) && known.Code != "unavailable" {
			return err
		}
		c.Close()
		if !reused || attempt > 0 {
			return err
		}
	}
}

func (c *Client) Metadata(ctx context.Context, id, _ string) (drive.File, error) {
	server, name, folder, err := split(id)
	if err != nil {
		return drive.File{}, err
	}
	bounded, cancel := context.WithTimeout(ctx, stallLimit)
	defer cancel()
	var found entry
	if err = c.use(bounded, server, name, func(s share) (err error) { found, err = s.Stat(bounded, folder); return }); err != nil {
		return drive.File{}, err
	}
	// The folder's own name; for a whole share, the name of the share.
	found.Name = id[strings.LastIndex(id, `\`)+1:]
	if !found.Folder && !found.Link {
		return drive.File{}, &drive.Error{Code: "not_found", Message: "The network address is a file, not a folder."}
	}
	out := describe(id, found)
	if found.Link {
		// The owner named this folder, so a link is fine here. Inside it, links are skipped.
		out.MIME = drive.FolderMIME
	}
	return out, nil
}

func (c *Client) Children(ctx context.Context, id, _ string) ([]drive.File, error) {
	server, name, folder, err := split(id)
	if err != nil {
		return nil, err
	}
	bounded, cancel := context.WithTimeout(ctx, listLimit)
	defer cancel()
	var found []entry
	if err = c.use(bounded, server, name, func(s share) (err error) { found, err = s.List(bounded, folder); return }); err != nil {
		return nil, err
	}
	out := make([]drive.File, 0, len(found))
	for _, item := range found {
		if item.Name == "" || item.Name == "." || item.Name == ".." || windowsOwn(item) {
			continue
		}
		if strings.ContainsAny(item.Name, `\/`) {
			return nil, errors.New("the server returned an impossible file name")
		}
		out = append(out, describe(id+`\`+item.Name, item))
	}
	return out, nil
}

// windowsOwn recognises what Windows keeps for itself in a folder. Hidden files are the
// owner's and are copied. A folder marked as system is usually one with its own icon.
func windowsOwn(item entry) bool {
	switch strings.ToLower(item.Name) {
	case "thumbs.db", "desktop.ini", "$recycle.bin", "system volume information":
		return true
	}
	return item.System && !item.Folder
}

func describe(id string, item entry) drive.File {
	out := drive.File{ID: id, Name: item.Name, MIME: "application/octet-stream", Modified: item.Modified.UTC().Format(time.RFC3339Nano)}
	switch {
	case item.Link:
		out.MIME = drive.LinkMIME
	case item.Folder:
		out.MIME = drive.FolderMIME
	default:
		out.Size = strconv.FormatInt(item.Size, 10)
	}
	return out
}

var errChanged = &drive.Error{Code: "changed", Message: "The file changed on the server since the preview. It is copied at the next run."}

// Open reads a file. A share gives no checksum, so the file must have the size and time
// of the preview both before the first byte and after the last.
func (c *Client) Open(ctx context.Context, wanted drive.File) (io.ReadCloser, error) {
	server, name, path, err := split(wanted.ID)
	if err != nil {
		return nil, err
	}
	reading, cancel := context.WithCancel(ctx)
	body := &reader{cancel: cancel, wanted: wanted, parent: ctx}
	stall := time.AfterFunc(stallLimit, cancel)
	defer stall.Stop()
	err = c.use(reading, server, name, func(s share) (err error) { body.file, err = s.Open(reading, path); return })
	if err == nil {
		err = body.check()
	}
	if err != nil {
		// Closing the body cancels reading, so ask whether it stalled before that.
		stalled := ctx.Err() == nil && reading.Err() != nil
		body.Close()
		if stalled {
			err = errStalled
		}
		return nil, err
	}
	return body, nil
}

var errStalled = &drive.Error{Code: "unavailable", Message: "The server stopped answering."}

type reader struct {
	file   file
	wanted drive.File
	parent context.Context
	cancel context.CancelFunc
}

func (r *reader) check() error {
	now, err := r.file.Stat()
	if err != nil {
		return err
	}
	if strconv.FormatInt(now.Size, 10) != r.wanted.Size || !now.Modified.Equal(r.wanted.ModifiedAt()) {
		return errChanged
	}
	return nil
}

func (r *reader) Read(buffer []byte) (int, error) {
	stall := time.AfterFunc(stallLimit, r.cancel)
	defer stall.Stop()
	n, err := r.file.Read(buffer)
	if err == io.EOF {
		if changed := r.check(); changed != nil {
			err = changed
		}
	}
	if err != nil && err != io.EOF && r.parent.Err() == nil && errors.Is(err, context.Canceled) {
		err = errStalled
	}
	return n, err
}

func (r *reader) Close() error {
	defer r.cancel()
	if r.file == nil {
		return nil
	}
	return r.file.Close()
}

// Check signs in to a server and leaves again.
func Check(ctx context.Context, server string, login Login) error {
	if !uncpath.ValidServer(server) {
		return errors.New("invalid server name")
	}
	bounded, cancel := context.WithTimeout(ctx, connectLimit)
	defer cancel()
	return checkLogin(bounded, server, login)
}
