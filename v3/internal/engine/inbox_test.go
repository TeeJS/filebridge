package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/model"
)

func putRunFixture(t *testing.T, e *Engine, jobID, state string, created time.Time) string {
	t.Helper()
	id, finished := model.ID(), created.Add(time.Minute)
	restoreFixtureRow(t, e.State, "run", id, jobID, state, runRecord{View: model.Run{ID: id, JobID: jobID, JobName: "Job", State: state, CreatedAt: created, FinishedAt: &finished}})
	return id
}

func inboxRuns(t *testing.T, e *Engine, p auth.Principal) (model.Inbox, []string) {
	t.Helper()
	inbox, err := e.Inbox(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, run := range inbox.Failures {
		ids = append(ids, run.ID)
	}
	slices.Sort(ids)
	return inbox, ids
}

func sorted(ids ...string) []string {
	slices.Sort(ids)
	return ids
}

func TestInboxReadDismissAndClear(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	start := time.Now().UTC().Add(-time.Hour)
	first := putRunFixture(t, e, job.ID, "failed", start)
	second := putRunFixture(t, e, job.ID, "needs_login", start.Add(5*time.Minute))
	third := putRunFixture(t, e, job.ID, "interrupted", start.Add(10*time.Minute))
	preview, err := e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "inbox-first-preview"})
	if err != nil {
		t.Fatal(err)
	}
	if inbox, ids := inboxRuns(t, e, owner); !slices.Equal(ids, sorted(first, second, third)) || len(inbox.Proposals) != 1 || len(inbox.Read) != 0 {
		t.Fatalf("fresh inbox: %+v", inbox)
	}

	items := []InboxItem{{Kind: "run", ID: first}, {Kind: "proposal", ID: preview.ID}}
	if err = e.MarkInbox(ctx, owner, InboxMarkInput{Action: "read", Items: items}); err != nil {
		t.Fatal(err)
	}
	inbox, ids := inboxRuns(t, e, owner)
	if len(ids) != 3 || len(inbox.Proposals) != 1 || !slices.Contains(inbox.Read, "run:"+first) || !slices.Contains(inbox.Read, "proposal:"+preview.ID) || len(inbox.Read) != 2 {
		t.Fatalf("reading removed an entry or was not kept: %+v", inbox)
	}
	if err = e.MarkInbox(ctx, owner, InboxMarkInput{Action: "unread", Items: items[:1]}); err != nil {
		t.Fatal(err)
	}
	if inbox, _ = inboxRuns(t, e, owner); !slices.Equal(inbox.Read, []string{"proposal:" + preview.ID}) {
		t.Fatalf("unread: %v", inbox.Read)
	}

	if err = e.MarkInbox(ctx, owner, InboxMarkInput{Action: "dismiss", Items: items}); err != nil {
		t.Fatal(err)
	}
	if inbox, ids = inboxRuns(t, e, owner); !slices.Equal(ids, sorted(second, third)) || len(inbox.Proposals) != 0 || len(inbox.Read) != 0 {
		t.Fatalf("dismiss: %+v", inbox)
	}
	if rejected, _ := e.ListProposals(ctx, owner, job.ID, "rejected", 0, 50); rejected.Total != 1 {
		t.Fatal("a dismissed preview was hidden but still waits", rejected)
	}

	// Clearing covers what was shown, not what arrived meanwhile.
	listed, err := e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "inbox-second-preview"})
	if err != nil {
		t.Fatal(err)
	}
	later, err := e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "inbox-later-preview"})
	if err != nil {
		t.Fatal(err)
	}
	through := start.Add(6 * time.Minute) // when the second run finished
	if err = e.ClearInbox(ctx, owner, InboxClearInput{ProposalIDs: []string{listed.ID}, FailuresThrough: &through}); err != nil {
		t.Fatal(err)
	}
	if inbox, ids = inboxRuns(t, e, owner); !slices.Equal(ids, []string{third}) || len(inbox.Proposals) != 1 || inbox.Proposals[0].ID != later.ID {
		t.Fatalf("clear: %+v", inbox)
	}
	if runs, _ := e.ListRuns(ctx, owner, job.ID, "", 0, 50); runs.Total != 3 {
		t.Fatal("clearing the Inbox removed history", runs.Total)
	}
	// Clearing again, with a preview already decided, is harmless.
	if err = e.ClearInbox(ctx, owner, InboxClearInput{ProposalIDs: []string{listed.ID}}); err != nil {
		t.Fatal(err)
	}
}

func TestLaterSuccessDropsOlderFailuresOfThatJobOnly(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	start := time.Now().UTC().Add(-time.Hour)
	putRunFixture(t, e, job.ID, "failed", start)
	other := putRunFixture(t, e, "another-job", "failed", start)
	putRunFixture(t, e, job.ID, "succeeded", start.Add(5*time.Minute))
	again := putRunFixture(t, e, job.ID, "failed", start.Add(10*time.Minute))
	if _, ids := inboxRuns(t, e, owner); !slices.Equal(ids, sorted(other, again)) {
		t.Fatalf("failures left: %v, want %v", ids, sorted(other, again))
	}
}

func TestAScheduledRunThatNeverStartedCanBeDismissed(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	id, at := model.RequestKey("schedule_failure", "claim"), time.Now().UTC().Add(-time.Hour)
	restoreFixtureRow(t, e.State, "run", id, job.ID, "needs_login", runRecord{View: model.Run{ID: id, JobID: job.ID, State: "needs_login", Trigger: "schedule", CreatedAt: at, FinishedAt: &at}})
	for _, action := range []string{"read", "unread", "dismiss"} {
		if err := e.MarkInbox(ctx, owner, InboxMarkInput{Action: action, Items: []InboxItem{{Kind: "run", ID: id}}}); err != nil {
			t.Fatal(action, err)
		}
	}
	if _, ids := inboxRuns(t, e, owner); len(ids) != 0 {
		t.Fatal("still listed", ids)
	}
}

func TestInboxMarksAreOwnerOnlyAndChecked(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	run := putRunFixture(t, e, job.ID, "failed", time.Now().UTC().Add(-time.Hour))
	agent, _ := testAgent(t, e, job.ID, "Agent")
	dismiss := InboxMarkInput{Action: "dismiss", Items: []InboxItem{{Kind: "run", ID: run}}}
	if err := e.MarkInbox(ctx, agent, dismiss); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent dismissed the owner's entry", err)
	}
	if err := e.ClearInbox(ctx, agent, InboxClearInput{}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent cleared the owner's Inbox", err)
	}
	for _, bad := range []InboxMarkInput{
		{Action: "dismiss"},
		{Action: "delete", Items: dismiss.Items},
		{Action: "dismiss", Items: []InboxItem{{Kind: "account", ID: run}}},
		{Action: "read", Items: []InboxItem{{Kind: "run", ID: "not-an-id"}}},
	} {
		if err := e.MarkInbox(ctx, owner, bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if _, ids := inboxRuns(t, e, owner); len(ids) != 1 {
		t.Fatal("a refused change hid an entry", ids)
	}
}
