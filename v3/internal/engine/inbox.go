package engine

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// inboxMarks is what the owner has read and cleared. It hides entries from the Inbox
// only: runs stay in History. Sign-ins and recovery reviews cannot be read or cleared
// away, because they stay true until they are dealt with.
type inboxMarks struct {
	// Read holds "proposal:<id>" and "run:<id>" keys.
	Read map[string]bool
	// Dismissed holds run IDs cleared one at a time.
	Dismissed map[string]bool
	// ClearedThrough hides every failure that finished at or before it.
	ClearedThrough time.Time
}

const inboxMarksKind, inboxMarksID = "inbox_marks", "owner"

// The Inbox shows at most this many failures, and one request marks at most this many.
const inboxLimit = 200

// runID also matches a scheduled run that failed before it could start. Such a run is
// named after its place in the schedule (see saveScheduleClaim), which makes it longer.
var runID = regexp.MustCompile(`^(?:[0-9a-f]{32}|[0-9a-f]{64})$`)

type InboxItem struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
type InboxMarkInput struct {
	Action string      `json:"action"`
	Items  []InboxItem `json:"items"`
}

// InboxClearInput names what the owner was looking at, so that clearing never rejects
// or hides something that arrived a moment later.
type InboxClearInput struct {
	ProposalIDs     []string   `json:"proposalIds"`
	FailuresThrough *time.Time `json:"failuresThrough,omitempty"`
}

func readInboxMarks(ctx context.Context, from recordGetter) (inboxMarks, int64, error) {
	row, err := from.Get(ctx, inboxMarksKind, inboxMarksID)
	marks := inboxMarks{}
	if err == nil {
		marks, err = store.Decode[inboxMarks](row)
	} else if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	if marks.Read == nil {
		marks.Read = map[string]bool{}
	}
	if marks.Dismissed == nil {
		marks.Dismissed = map[string]bool{}
	}
	return marks, row.Version, err
}

func runEnded(run model.Run) time.Time {
	if run.FinishedAt != nil {
		return *run.FinishedAt
	}
	return run.CreatedAt
}

// ownerInbox leaves out failures the owner cleared and those a later successful run of
// the same job made moot, and reports which of the rest were read. It reads the runs
// itself, newest first, because the limit applies to what is left.
func (e *Engine) ownerInbox(ctx context.Context, inbox *model.Inbox) error {
	marks, _, err := readInboxMarks(ctx, e.State)
	if err != nil {
		return err
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "run", Limit: 100000})
	if err != nil {
		return err
	}
	lastGood := map[string]time.Time{}
	failed := []model.Run{}
	for _, row := range rows.Items {
		value, err := store.Decode[runRecord](row)
		if err != nil {
			return err
		}
		run := value.View
		switch run.State {
		case "succeeded":
			if run.CreatedAt.After(lastGood[run.JobID]) {
				lastGood[run.JobID] = run.CreatedAt
			}
		case "failed", "interrupted", "needs_login":
			failed = append(failed, run)
		}
	}
	failures := []model.Run{}
	for _, run := range failed {
		if marks.Dismissed[run.ID] || !runEnded(run).After(marks.ClearedThrough) || lastGood[run.JobID].After(run.CreatedAt) {
			continue
		}
		if len(failures) == inboxLimit {
			break
		}
		failures = append(failures, run)
		if marks.Read["run:"+run.ID] {
			inbox.Read = append(inbox.Read, "run:"+run.ID)
		}
	}
	inbox.Failures = failures
	for _, proposal := range inbox.Proposals {
		if marks.Read["proposal:"+proposal.ID] {
			inbox.Read = append(inbox.Read, "proposal:"+proposal.ID)
		}
	}
	return nil
}

func (e *Engine) updateInboxMarks(ctx context.Context, p auth.Principal, change func(*inboxMarks)) error {
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		owner, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if owner.Role != "admin" {
			return auth.ErrForbidden
		}
		marks, version, err := readInboxMarks(ctx, tx)
		if err != nil {
			return err
		}
		change(&marks)
		next, err := store.Encode(inboxMarksKind, inboxMarksID, marks)
		if err != nil {
			return err
		}
		_, err = tx.Put(ctx, next, version)
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "inbox", ID: inboxMarksID})
	}
	return err
}

// rejectListed rejects previews that still wait; one already decided is left as it is.
func (e *Engine) rejectListed(ctx context.Context, p auth.Principal, ids []string) error {
	for _, id := range ids {
		var failure *Error
		_, err := e.DecideProposal(ctx, p, id, false)
		if err != nil && !errors.Is(err, store.ErrNotFound) && !(errors.As(err, &failure) && failure.Code == "stale_proposal") {
			return err
		}
	}
	return nil
}

// MarkInbox marks entries read or unread, or dismisses them. Dismissing a preview
// rejects it: left waiting out of sight, it would hold back the job's next schedule.
func (e *Engine) MarkInbox(ctx context.Context, p auth.Principal, input InboxMarkInput) error {
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	if len(input.Items) < 1 || len(input.Items) > 2*inboxLimit || (input.Action != "read" && input.Action != "unread" && input.Action != "dismiss") {
		return fail("validation", "Choose read, unread or dismiss and 1 to 400 Inbox entries.")
	}
	proposals := []string{}
	for _, item := range input.Items {
		valid := item.Kind == "proposal" && opaqueID.MatchString(item.ID) || item.Kind == "run" && runID.MatchString(item.ID)
		if !valid {
			return fail("validation", "Only previews and failed runs can be marked; sign-ins and file reviews stay until they are done.")
		}
		if item.Kind == "proposal" {
			proposals = append(proposals, item.ID)
		}
	}
	if input.Action == "dismiss" {
		if err := e.rejectListed(ctx, p, proposals); err != nil {
			return err
		}
	}
	return e.updateInboxMarks(ctx, p, func(marks *inboxMarks) {
		for _, item := range input.Items {
			key := item.Kind + ":" + item.ID
			if input.Action == "read" {
				marks.Read[key] = true
				continue
			}
			delete(marks.Read, key)
			if input.Action == "dismiss" && item.Kind == "run" {
				marks.Dismissed[item.ID] = true
			}
		}
	})
}

// ClearInbox rejects the listed previews and hides the failures shown. History keeps
// every run, and no file is touched.
func (e *Engine) ClearInbox(ctx context.Context, p auth.Principal, input InboxClearInput) error {
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	if len(input.ProposalIDs) > inboxLimit {
		return fail("validation", "Clear at most 200 previews at a time.")
	}
	for _, id := range input.ProposalIDs {
		if !opaqueID.MatchString(id) {
			return fail("validation", "Clear only previews listed in the Inbox.")
		}
	}
	if err := e.rejectListed(ctx, p, input.ProposalIDs); err != nil {
		return err
	}
	return e.updateInboxMarks(ctx, p, func(marks *inboxMarks) {
		for _, id := range input.ProposalIDs {
			delete(marks.Read, "proposal:"+id)
		}
		if input.FailuresThrough == nil {
			return
		}
		through := *input.FailuresThrough
		if now := time.Now().UTC(); through.After(now) {
			through = now
		}
		if through.After(marks.ClearedThrough) {
			marks.ClearedThrough = through
		}
	})
}
