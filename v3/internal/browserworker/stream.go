package browserworker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/pathguard"
)

// Handler receives every validated event of a task in order, the final "end" event
// included. Returning an error stops reading, disconnects from the worker (which
// cancels the task there) and is returned from RunTask unchanged.
//
// A handler may take as long as it needs, for example to verify a staged file. The
// stream's idle limit is paused while it runs.
type Handler func(Event) error

// End error kinds the worker uses on the final event.
const (
	EndCancelled   = "cancelled"
	EndNeedsLogin  = "needs-login"
	EndProfileBusy = "profile-busy"
	EndSpoolFull   = "spool_full"
)

var (
	fileIDPattern    = regexp.MustCompile(`^i[0-9]{4}-f[0-9]{3}$`)
	sha256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	errorKindPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)
	hostPattern      = regexp.MustCompile(`^[a-z0-9.\-:\[\]]{1,260}$`)
)

const maxItemIDBytes = 2048

// RunTask starts a task and reads its event stream to the end.
//
// A nil error means the worker finished the stream with a valid "end" event, which is
// returned. That is not the same as the task succeeding: check OK, Stopped and
// ErrorKind on it. Any error means the stream is not to be trusted past the events
// the handler already accepted, and the task's remaining staged files must not be
// used. After RunTask returns, whatever the outcome, the engine calls DeleteTask once
// it is finished with the task's files.
//
// Cancelling ctx disconnects, which cancels the task on the worker.
func (c *Client) RunTask(ctx context.Context, task Task, handle Handler) (Event, error) {
	if handle == nil {
		return Event{}, requestError("A task needs an event handler.")
	}
	if err := checkTask(task); err != nil {
		return Event{}, err
	}
	if task.SeenItemIDs == nil {
		task.SeenItemIDs = []string{} // the worker requires a list, not null
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	opening := time.AfterFunc(streamOpenTimeout, func() { cancel(errOpenTimeout) })
	response, err := c.send(ctx, http.MethodPost, "/v1/tasks", task)
	opening.Stop()
	if err != nil {
		return Event{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Event{}, responseError(ctx, response)
	}
	if mediaType(response.Header.Get("Content-Type")) != "application/x-ndjson" {
		return Event{}, protocolError("The browser worker did not open an event stream for the task.")
	}

	idle := time.AfterFunc(c.streamIdle, func() { cancel(errStalled) })
	defer idle.Stop()
	reader := bufio.NewReaderSize(response.Body, 64<<10)
	state := newStreamState(task)
	for {
		line, err := readLine(reader, maxEventBytes)
		if err != nil {
			switch {
			case errors.Is(err, errTooLarge):
				return Event{}, protocolError("The browser worker sent an event larger than the contract allows.")
			case errors.Is(err, io.EOF) && context.Cause(ctx) == nil:
				return Event{}, protocolError("The browser worker closed the task stream before the task ended.")
			default:
				return Event{}, transportError(ctx, err)
			}
		}
		idle.Reset(c.streamIdle)
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue // heartbeat
		}
		var event Event
		if json.Unmarshal(line, &event) != nil {
			return Event{}, protocolError("The browser worker sent an event that could not be read.")
		}
		if err := state.accept(&event); err != nil {
			return Event{}, err
		}
		idle.Stop()
		if err := handle(event); err != nil {
			return Event{}, err
		}
		if event.Type == EventEnd {
			return event, nil
		}
		if context.Cause(ctx) != nil {
			return Event{}, transportError(ctx, context.Cause(ctx))
		}
		idle.Reset(c.streamIdle)
	}
}

// readLine returns the next line without its terminator. A final line with no
// terminator is a truncated stream and is reported as io.EOF.
func readLine(reader *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		if len(line)+len(part) > limit {
			return nil, errTooLarge
		}
		line = append(line, part...)
		if err == nil {
			return line, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}

func checkTask(task Task) error {
	switch {
	case task.Protocol != Protocol:
		return requestError("The task uses an unsupported worker protocol version.")
	case !taskIDPattern.MatchString(task.TaskID):
		return requestError("The task id must be 32 lower-case hex characters.")
	case task.Kind != KindPreview && task.Kind != KindCrawl:
		return requestError("The task kind must be preview or crawl.")
	case !profilePattern.MatchString(task.Profile):
		return requestError("The browser profile name is not valid.")
	case task.MaxItems < 0:
		return requestError("The item limit cannot be negative.")
	case task.Limits.MaxFileBytes <= 0:
		return requestError("The task needs a positive file size limit.")
	case task.ItemIDs != nil && len(task.ItemIDs) == 0:
		// An empty list would be left out of the request, and the worker would then
		// treat the task as unrestricted.
		return requestError("Name at least one item to fetch, or leave the item list out.")
	}
	return nil
}

// streamState checks each event against the task that was sent and against the
// order the contract requires. The worker handles provider content, so everything
// it reports is treated as untrusted until it passes here, and again in the engine.
type streamState struct {
	task Task
	// only is the authorized identity set when the task named its items.
	only map[string]struct{}
	seen map[string]struct{}
	// listed holds every identity announced by item or item-start.
	listed map[string]struct{}
	// paths holds every staged path of the task; one is never reported twice.
	paths map[string]struct{}
	// active is the item between item-start and item-done.
	active    string
	hasActive bool
	// staged and stagedKeys are the active item's file names, as sent and folded.
	staged     []string
	stagedKeys map[string]struct{}
	// failed is set by needs-login or fatal; the task can then only end stopped.
	failed bool
}

func newStreamState(task Task) *streamState {
	state := &streamState{task: task, seen: map[string]struct{}{}, listed: map[string]struct{}{}, paths: map[string]struct{}{}}
	if task.ItemIDs != nil {
		state.only = map[string]struct{}{}
		for _, id := range task.ItemIDs {
			state.only[id] = struct{}{}
		}
	} else {
		for _, id := range task.SeenItemIDs {
			state.seen[id] = struct{}{}
		}
	}
	return state
}

func outOfContract(what string) error {
	return protocolError("The browser worker sent " + what + ", which the contract does not allow.")
}

func (s *streamState) accept(event *Event) error {
	if event.TaskID != s.task.TaskID {
		return outOfContract("an event for another task")
	}
	// Display text is cleaned; identity, path and code fields must already be clean.
	event.RawName, event.RawCollection = event.Name, event.Collection
	event.Name = cleanText(event.Name, maxNameRunes)
	event.Collection = cleanText(event.Collection, maxNameRunes)
	event.Phase = cleanText(event.Phase, 80)
	event.Error = cleanText(event.Error, maxMessageRunes)
	event.ContentType = cleanText(event.ContentType, 120)
	if event.FinalURLHost != "" && !hostPattern.MatchString(event.FinalURLHost) {
		event.FinalURLHost = ""
	}
	if event.ErrorKind != "" && !errorKindPattern.MatchString(event.ErrorKind) {
		return outOfContract("a malformed error kind")
	}
	if event.ItemID != "" {
		if err := s.checkItemID(event.ItemID); err != nil {
			return err
		}
	}

	if event.CollectionID != "" && !plainIdentity(event.CollectionID) {
		return outOfContract("a malformed collection identity")
	}

	switch event.Type {
	case EventCollection:
		if s.task.Kind != KindPreview || s.task.MaxCollections <= 0 || event.CollectionID == "" {
			return outOfContract("a collection that was not asked for")
		}
	case EventProgress:
		if !s.hasActive || event.ItemID != s.active || event.Bytes < 0 || event.File < 1 || event.File > event.FileCount {
			return outOfContract("progress of a file outside its item")
		}
		// For display only; the name that counts comes with file-staged.
		event.Filename = cleanText(event.Filename, maxNameRunes)
	case EventPhase:
		if event.Phase == "" {
			return outOfContract("a phase event with no phase")
		}
	case EventBlocked:
	case EventItem:
		if s.task.Kind != KindPreview {
			return outOfContract("a preview item during a crawl")
		}
		return s.announce(event)
	case EventItemStart:
		if s.task.Kind != KindCrawl {
			return outOfContract("a download start during a preview")
		}
		if s.hasActive {
			return outOfContract("a new item before the previous one finished")
		}
		if err := s.announce(event); err != nil {
			return err
		}
		s.active, s.hasActive = event.ItemID, true
		s.staged, s.stagedKeys = nil, map[string]struct{}{}
	case EventFileStaged:
		return s.stage(event)
	case EventItemDone:
		return s.finish(event)
	case EventNeedsLogin, EventFatal:
		if event.ErrorKind == "" {
			return outOfContract("a failure with no error kind")
		}
		s.failed = true
	case EventEnd:
		if event.OK == event.Stopped {
			return outOfContract("an end event that is neither finished nor stopped")
		}
		if event.OK && (s.hasActive || s.failed || event.ErrorKind != "") {
			return outOfContract("a successful end after an unfinished item or a failure")
		}
		if event.Stopped && event.ErrorKind == "" {
			return outOfContract("a stopped end with no error kind")
		}
	default:
		return outOfContract("an unknown event type")
	}
	return nil
}

func plainIdentity(id string) bool {
	return len(id) <= maxItemIDBytes && strings.HasPrefix(id, "/") && isCleanText(id) && !strings.ContainsAny(id, " ?#\\")
}

func (s *streamState) checkItemID(id string) error {
	if !plainIdentity(id) {
		return outOfContract("a malformed item identity")
	}
	if s.only != nil {
		if _, ok := s.only[id]; !ok {
			return outOfContract("an item that was not authorized for this task")
		}
	}
	return nil
}

// announce checks the fields shared by item and item-start.
func (s *streamState) announce(event *Event) error {
	if event.ItemID == "" || event.Name == "" {
		return outOfContract("an item with no identity or name")
	}
	if _, ok := s.seen[event.ItemID]; ok {
		return outOfContract("an item the engine had marked as already fetched")
	}
	if _, ok := s.listed[event.ItemID]; ok {
		return outOfContract("the same item twice")
	}
	if len(s.listed) >= s.task.MaxItems {
		return outOfContract("more items than the task's limit")
	}
	if len(event.RelativeFolder) > 1024 || pathguard.Relative(event.RelativeFolder) != nil {
		return outOfContract("an unsafe destination folder")
	}
	if event.IssueDate != "" {
		if _, err := time.Parse("2006-01-02", event.IssueDate); err != nil {
			return outOfContract("a malformed issue date")
		}
	}
	s.listed[event.ItemID] = struct{}{}
	return nil
}

func (s *streamState) stage(event *Event) error {
	if s.task.Kind != KindCrawl || !s.hasActive || event.ItemID != s.active {
		return outOfContract("a staged file outside its item")
	}
	name := event.Filename
	if len(name) > 255 || strings.Contains(name, "/") || pathguard.Relative(name) != nil {
		return outOfContract("an unsafe file name")
	}
	key := pathguard.CollisionKey(name)
	if _, ok := s.stagedKeys[key]; ok {
		return outOfContract("two files with the same name for one item")
	}
	fileID, ok := strings.CutPrefix(event.RelativeStagedPath, s.task.TaskID+"/")
	if !ok || !fileIDPattern.MatchString(fileID) {
		return outOfContract("a staged path outside the task's own spool folder")
	}
	if _, ok := s.paths[event.RelativeStagedPath]; ok {
		return outOfContract("the same staged path twice")
	}
	if event.Bytes < 0 || event.Bytes > s.task.Limits.MaxFileBytes {
		return outOfContract("a staged file outside the task's size limit")
	}
	if !sha256Pattern.MatchString(event.SHA256) {
		return outOfContract("a staged file with no valid SHA-256")
	}
	s.paths[event.RelativeStagedPath] = struct{}{}
	s.stagedKeys[key] = struct{}{}
	s.staged = append(s.staged, name)
	return nil
}

func (s *streamState) finish(event *Event) error {
	if event.ItemID == "" {
		return outOfContract("a finished item with no identity")
	}
	if s.hasActive && event.ItemID != s.active {
		return outOfContract("a finished item that is not the one in progress")
	}
	if event.OK {
		if !s.hasActive {
			return outOfContract("a successful item that never started")
		}
		if event.ErrorKind != "" {
			return outOfContract("a successful item with an error kind")
		}
		// A success must list exactly the files that were staged for it, and at least one.
		if len(s.staged) == 0 || !slices.Equal(event.Files, s.staged) {
			return outOfContract("a successful item whose file list does not match its staged files")
		}
	} else if event.ErrorKind == "" {
		return outOfContract("a failed item with no error kind")
	}
	s.active, s.hasActive = "", false
	s.staged, s.stagedKeys = nil, nil
	return nil
}
