package smbsource

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/cloudsoda/go-smb2"
)

// This file is the only one that knows the SMB library.

const fileAttributeSystem = 0x4

func signIn(ctx context.Context, server string, login Login) (*smb2.Session, error) {
	initiator := &smb2.NTLMInitiator{User: login.User, Password: login.Password}
	if domain, user, found := strings.Cut(login.User, `\`); found {
		initiator.Domain, initiator.User = domain, user
	}
	if login.Guest {
		initiator = &smb2.NTLMInitiator{User: "Guest"}
	}
	session, err := (&smb2.Dialer{Initiator: initiator}).Dial(ctx, net.JoinHostPort(server, "445"))
	return session, explain(err, server)
}

func checkLogin(ctx context.Context, server string, login Login) error {
	session, err := signIn(ctx, server, login)
	if err != nil {
		return err
	}
	leave(session)
	return nil
}

func leave(session *smb2.Session) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session.WithContext(ctx).Logoff()
}

func dial(ctx context.Context, server, name string, login Login) (share, error) {
	session, err := signIn(ctx, server, login)
	if err != nil {
		return nil, err
	}
	mounted, err := session.WithContext(ctx).Mount(`\\` + server + `\` + name)
	if err != nil {
		leave(session)
		return nil, explain(err, server)
	}
	return &connection{server: server, session: session, share: mounted}, nil
}

type connection struct {
	server  string
	session *smb2.Session
	share   *smb2.Share
}

func (c *connection) Close() { leave(c.session) }

func (c *connection) Stat(ctx context.Context, name string) (entry, error) {
	info, err := c.share.WithContext(ctx).Stat(name)
	if err != nil {
		return entry{}, explain(err, c.server)
	}
	return translate(info), nil
}

func (c *connection) List(ctx context.Context, name string) ([]entry, error) {
	infos, err := c.share.WithContext(ctx).ReadDir(name)
	if err != nil {
		return nil, explain(err, c.server)
	}
	out := make([]entry, 0, len(infos))
	for _, info := range infos {
		out = append(out, translate(info))
	}
	return out, nil
}

func (c *connection) Open(ctx context.Context, name string) (file, error) {
	opened, err := c.share.WithContext(ctx).Open(name)
	if err != nil {
		return nil, explain(err, c.server)
	}
	return &openFile{File: opened, server: c.server}, nil
}

type openFile struct {
	*smb2.File
	server string
}

func (f *openFile) Read(buffer []byte) (int, error) {
	n, err := f.File.Read(buffer)
	if err != nil && err != io.EOF {
		err = explain(err, f.server)
	}
	return n, err
}

func (f *openFile) Stat() (entry, error) {
	info, err := f.File.Stat()
	if err != nil {
		return entry{}, explain(err, f.server)
	}
	return translate(info), nil
}

func translate(info os.FileInfo) entry {
	out := entry{Name: info.Name(), Size: info.Size(), Modified: info.ModTime(), Folder: info.IsDir(), Link: !info.IsDir() && !info.Mode().IsRegular()}
	if stat, ok := info.Sys().(*smb2.FileStat); ok {
		out.System = stat.FileAttributes&fileAttributeSystem != 0
	}
	return out
}

// explain turns the library's errors into what the owner can act on. The codes are
// Windows' own (MS-ERREF).
func explain(err error, server string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	var response *smb2.ResponseError
	if errors.As(err, &response) {
		switch response.Code {
		case 0xC000006D, 0xC0000064, 0xC000006A:
			return &drive.Error{Code: "needs_login", Message: server + " did not accept the user name or password."}
		case 0xC0000071, 0xC0000224:
			return &drive.Error{Code: "needs_login", Message: "The password for " + server + " has expired."}
		case 0xC000006E, 0xC000006F, 0xC0000070, 0xC0000072, 0xC0000193, 0xC0000234, 0xC000015B:
			return &drive.Error{Code: "needs_login", Message: server + " does not let this user sign in. The account may be locked, disabled or restricted."}
		case 0xC00000CC:
			return &drive.Error{Code: "not_found", Message: server + " has no share with this name."}
		case 0xC0000022:
			return &drive.Error{Code: "forbidden", Message: "The user is not allowed to read this on " + server + "."}
		case 0xC0000043:
			return &drive.Error{Code: "forbidden", Message: "The file is open in another program that does not share it."}
		case 0xC0000034, 0xC000003A, 0xC000000F:
			return &drive.Error{Code: "not_found", Message: "This file or folder does not exist on " + server + "."}
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return &drive.Error{Code: "not_found", Message: "This file or folder does not exist on " + server + "."}
	}
	if errors.Is(err, os.ErrPermission) {
		return &drive.Error{Code: "forbidden", Message: "The user is not allowed to read this on " + server + "."}
	}
	var name *net.DNSError
	if errors.As(err, &name) {
		return &drive.Error{Code: "unavailable", Message: "The server name " + server + " could not be found. If the name is right, use the server's IP address instead."}
	}
	return &drive.Error{Code: "unavailable", Message: server + " did not answer, or the connection was lost. Check that it is switched on and shares files."}
}
