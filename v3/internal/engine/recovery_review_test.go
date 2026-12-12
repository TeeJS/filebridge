package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

func TestRecoveryReviewPreservesEveryFileAndLatchAndIsTerminalAcrossRestore(t *testing.T) {
	e, owner := testEngine(t)
	ctx := context.Background()
	intent := transfer.Intent{ID: model.ID(), RunID: "past-run", RootID: "pilot", RelativePath: "models/model.stl", State: "needs_review", Fault: "conflicting current and preserved bytes", UpdatedAt: time.Now().UTC()}
	if err := e.State.Put(ctx, intent); err != nil {
		t.Fatal(err)
	}
	reviews, err := e.Recoveries(ctx, owner)
	if err != nil || len(reviews) != 1 || reviews[0].Version != 1 || len(reviews[0].ArtifactPaths) != 4 {
		t.Fatalf("missing review details: %+v %v", reviews, err)
	}
	root, writer, _ := e.Root("pilot")
	if err = root.MkdirAll("models", 0700); err != nil {
		t.Fatal(err)
	}
	paths := append([]string{intent.RelativePath, "models/.filebridge3-unknown.part"}, reviews[0].ArtifactPaths...)
	for _, name := range paths {
		if err = root.WriteFile(name, []byte("preserve:"+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e.latchRoot("pilot", "fixture requires offline review")
	// A closed destination handle must not matter to a database-only action.
	if err = root.Close(); err != nil {
		t.Fatal(err)
	}
	view, err := e.ReviewRecovery(ctx, owner, intent.ID, reviews[0].Version, true)
	if err != nil || view.ID != intent.ID || view.ReviewedAt.IsZero() || view.ReviewedBy != "Owner" {
		t.Fatalf("review failed: %+v %v", view, err)
	}
	if e.roots["pilot"].view.Available || e.roots["pilot"].view.Reason != "fixture requires offline review" {
		t.Fatal("review released or changed the destination latch")
	}
	again, err := e.ReviewRecovery(ctx, owner, intent.ID, reviews[0].Version, true)
	if err != nil || again != view {
		t.Fatalf("lost-response retry was not idempotent: %+v %v", again, err)
	}
	if _, err = e.ReviewRecovery(ctx, owner, intent.ID, reviews[0].Version+1, true); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("different reviewed version accepted: %v", err)
	}
	row, _ := e.State.Get(ctx, "intent", intent.ID)
	value, _ := store.Decode[transfer.Intent](row)
	if row.State != "reviewed" || value.State != "reviewed" || value.Fault != intent.Fault || row.Version != 2 {
		t.Fatal("review lost fault or changed more than once", value)
	}
	auditRow, err := e.State.Get(ctx, "recovery_review", intent.ID)
	audit, decodeErr := store.Decode[recoveryReviewAudit](auditRow)
	if err != nil || decodeErr != nil || audit.Intent != intent || audit.CredentialID != "management" || audit.View != view {
		t.Fatal("missing original review evidence", audit, err, decodeErr)
	}
	if pending, err := e.State.Pending(ctx); err != nil || len(pending) != 0 {
		t.Fatal("reviewed intent is recoverable", pending, err)
	}
	if failures := writer.Recover(ctx, "pilot"); len(failures) != 0 {
		t.Fatal("reviewed intent reached closed filesystem handle", failures)
	}
	if reviews, err = e.Recoveries(ctx, owner); err != nil || len(reviews) != 0 {
		t.Fatal("reviewed item stayed in Inbox", reviews, err)
	}
	if err = e.Close(); err != nil {
		// The deliberately closed handle may report a close error.
		if !errors.Is(err, os.ErrClosed) {
			t.Fatal(err)
		}
	}
	stampRestoreEngineFixture(t, e)
	if _, err = PrepareRestoredState(ctx, e.State, e.InstanceID, strings.Repeat("a", 64), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	after, _ := e.State.Get(ctx, "intent", intent.ID)
	if after.Version != row.Version || string(after.Payload) != string(row.Payload) {
		t.Fatal("restore reopened a completed review")
	}
	for _, name := range paths {
		data, err := os.ReadFile(filepath.Join(e.Options.Roots[0].Path, filepath.FromSlash(name)))
		if err != nil || string(data) != "preserve:"+name {
			t.Fatalf("review/recovery/restore changed %s: %q %v", name, data, err)
		}
	}
}

func TestRecoveryReviewRejectsAgentsStaleUnconfirmedAndActiveRun(t *testing.T) {
	e, owner, job, _ := setupRun(t, true)
	ctx := context.Background()
	run, err := e.RunJob(ctx, owner, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "review-active-run"})
	if err != nil {
		t.Fatal(err)
	}
	intent := transfer.Intent{ID: model.ID(), RunID: run.ID, RootID: "pilot", RelativePath: "models/model.stl", State: "needs_review"}
	if err = e.State.Put(ctx, intent); err != nil {
		t.Fatal(err)
	}
	_, token, err := e.Auth.Create(ctx, "Review reader", []string{"runs:read", "jobs:run"}, []string{job.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := e.Auth.Authenticate(ctx, "Bearer "+token)
	if items, err := e.Recoveries(ctx, agent); err != nil || len(items) != 0 {
		t.Fatal("agent received owner recovery paths", items, err)
	}
	if _, err = e.ReviewRecovery(ctx, agent, intent.ID, 1, true); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("agent acknowledged recovery: %v", err)
	}
	for _, input := range []struct {
		version   int64
		confirmed bool
	}{{1, false}, {0, true}, {2, true}, {1, true}} {
		if _, err = e.ReviewRecovery(ctx, owner, intent.ID, input.version, input.confirmed); err == nil {
			t.Fatalf("unsafe review accepted: %+v", input)
		}
	}
	row, _ := e.State.Get(ctx, "intent", intent.ID)
	if row.State != "needs_review" || row.Version != 1 {
		t.Fatal("refused review changed intent")
	}
	if _, err = e.State.Get(ctx, "recovery_review", intent.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("refused review wrote audit", err)
	}
	if _, err = e.CancelRun(ctx, owner, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = e.ReviewRecovery(ctx, owner, intent.ID, 1, true); err != nil {
		t.Fatal(err)
	}
}
