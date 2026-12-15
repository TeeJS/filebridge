package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// stuckSource lists one file at the top and then hangs in a subfolder.
type stuckSource struct {
	*fakeSource
	entered chan struct{}
}

func (s *stuckSource) Children(ctx context.Context, id, _ string) ([]drive.File, error) {
	if id == "root" {
		return []drive.File{s.file, {ID: "sub", Name: "sub", MIME: drive.FolderMIME}}, nil
	}
	close(s.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRunPlanningShowsProgressAndCancels(t *testing.T) {
	e, owner, job, first := setupRun(t, false)
	ctx := context.Background()
	source := &stuckSource{fakeSource: first, entered: make(chan struct{})}
	e.Options.DriveSource = source
	done := make(chan error, 1)
	go func() {
		_, err := e.RunJob(ctx, owner, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "run-to-be-cancelled"})
		done <- err
	}()
	select {
	case <-source.entered:
	case err := <-done:
		t.Fatal("planning ended early", err)
	case <-time.After(5 * time.Second):
		t.Fatal("planning did not start")
	}
	active, err := e.ActivePreviews(ctx, owner)
	if err != nil || len(active) != 1 {
		t.Fatal("running preview not listed", active, err)
	}
	if got := active[0]; got.JobID != job.ID || got.JobName != job.Name || got.Detail != "sub" || got.Done != 1 || !strings.Contains(got.Phase, "2 folders, 1 file") || got.Scheduled || got.Cancelling {
		t.Fatalf("activity does not say what is happening: %+v", got)
	}
	agent, _ := testAgent(t, e, job.ID, "Agent")
	if err = e.CancelPreview(ctx, agent, job.ID); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent cancelled the owner's preview", err)
	}
	if err = e.CancelPreview(ctx, owner, job.ID); err != nil {
		t.Fatal(err)
	}
	var failure *Error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not stop the preview")
	}
	if !errors.As(err, &failure) || failure.Code != "cancelled" {
		t.Fatalf("cancelled run reported %v", err)
	}
	if active, _ = e.ActivePreviews(ctx, owner); len(active) != 0 {
		t.Fatal("finished preview still listed", active)
	}
	if err = e.CancelPreview(ctx, owner, job.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("cancelling nothing did not report it", err)
	}
	runs, err := e.ListRuns(ctx, owner, job.ID, "", 0, 50)
	if err != nil || runs.Total != 0 {
		t.Fatal("cancelled planning still queued a run", runs, err)
	}
	e.Options.DriveSource = first
	if _, err = e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "preview-after-cancel"}); err != nil {
		t.Fatal("the job stayed busy after a cancel", err)
	}
}

func TestCancelAfterPlanningFinishedStillStops(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx, settle, end := e.startPreviewActivity(context.Background(), job.ID, job.Name, false)
	defer end()
	if err := e.CancelPreview(context.Background(), owner, job.ID); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("cancel did not end the planning context")
	}
	var failure *Error
	if err := settle(nil); !errors.As(err, &failure) || failure.Code != "cancelled" {
		t.Fatalf("a cancelled plan went ahead: %v", err)
	}
}

func TestPreviewEventsReachOpenPages(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	changes, stop := e.Events.Subscribe()
	defer stop()
	_, _, end := e.startPreviewActivity(ctx, job.ID, job.Name, true)
	end()
	agent, _ := testAgent(t, e, "another-job", "Agent")
	for _, moment := range []string{"start", "end"} {
		change := <-changes
		if change.Kind != "preview" || !e.EventVisible(ctx, owner, change) {
			t.Fatalf("the owner's page is not told about a preview's %s: %+v", moment, change)
		}
		if e.EventVisible(ctx, agent, change) {
			t.Fatal("an agent saw another job's preview")
		}
	}
}

func TestCancelIsRefusedOncePlanningIsSettled(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	_, settle, end := e.startPreviewActivity(ctx, job.ID, job.Name, false)
	if err := settle(nil); err != nil {
		t.Fatal(err)
	}
	if active, err := e.ActivePreviews(ctx, owner); err != nil || len(active) != 1 {
		t.Fatal("preview left the list before its result was stored", active, err)
	}
	if err := e.CancelPreview(ctx, owner, job.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("a late cancel claimed to work", err)
	}
	end()
	if active, _ := e.ActivePreviews(ctx, owner); len(active) != 0 {
		t.Fatal("ended preview still listed", active)
	}
}
