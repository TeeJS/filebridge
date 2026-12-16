package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
)

// heldSource starts downloads, but delivers nothing before the gate opens.
type heldSource struct {
	*fakeSource
	opened chan struct{}
	gate   chan struct{}
}

func (s *heldSource) Open(ctx context.Context, _ drive.File) (io.ReadCloser, error) {
	s.opened <- struct{}{}
	select {
	case <-s.gate:
		return io.NopCloser(strings.NewReader(s.content)), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// queueCopies makes jobs like this one, each with a folder of its own, and queues a run of each.
func queueCopies(t *testing.T, e *Engine, p auth.Principal, first model.Job, count int) []string {
	t.Helper()
	ctx := context.Background()
	ids := []string{}
	for i := range count {
		draft := first.JobDraft
		draft.Name, draft.RelativeDestination = fmt.Sprintf("Copy %d", i), fmt.Sprintf("copies/%d", i)
		job, err := e.SaveJob(ctx, p, "", 0, draft)
		if err != nil {
			t.Fatal(err)
		}
		proposal, err := e.Preview(ctx, p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: fmt.Sprintf("copy-request-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		run, err := e.ApplyProposal(ctx, p, proposal.ID)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, run.ID)
	}
	return ids
}

func TestMaxRunsDownloadAtOnce(t *testing.T) {
	e, p, job, fake := setupRun(t, true)
	source := &heldSource{fakeSource: fake, opened: make(chan struct{}, 10), gate: make(chan struct{})}
	e.Options.DriveSource = source
	ids := queueCopies(t, e, p, job, 4)
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	starts := func(count int) {
		t.Helper()
		for range count {
			select {
			case <-source.opened:
			case <-time.After(10 * time.Second):
				t.Fatal("a run did not start")
			}
		}
		select {
		case <-source.opened:
			t.Fatal("more runs started than allowed")
		case <-time.After(150 * time.Millisecond):
		}
	}
	starts(2)
	three := 3
	if _, err := e.PatchConfig(context.Background(), p, ConfigPatch{MaxRuns: &three}); err != nil {
		t.Fatal(err)
	}
	starts(1)
	close(source.gate)
	for _, id := range ids {
		if run := waitRun(t, e, p, id); run.State != "succeeded" || run.Files != 1 {
			t.Fatalf("%+v", run)
		}
	}
}

func TestRunsOnOneSiteTakeTurns(t *testing.T) {
	e, p, job, f, _ := setupWeb(t)
	f.midway = func() {
		time.Sleep(150 * time.Millisecond) // time enough for another run to start
		running, err := e.ListRuns(context.Background(), p, "", "running", 0, 10)
		if err != nil || len(running.Items) != 1 {
			t.Errorf("%d runs on one site, %v", len(running.Items), err)
		}
	}
	ids := queueCopies(t, e, p, job, 2)
	if err := e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if run := waitRun(t, e, p, id); run.State != "succeeded" {
			t.Fatalf("%+v", run)
		}
	}
}

func TestLimitsAreCheckedSavedAndUsed(t *testing.T) {
	e, p := testEngine(t)
	ctx := context.Background()
	config, err := e.Config(ctx, p)
	if err != nil || config.MaxScans != 2 || config.MaxRuns != 2 || config.PreviewHours != 1 || e.PreviewLimit() != time.Hour {
		t.Fatalf("%+v %v", config, err)
	}
	for field, bad := range map[string]ConfigPatch{
		"maxScans":     {MaxScans: new(0)},
		"maxRuns":      {MaxRuns: new(11)},
		"previewHours": {PreviewHours: new(25)},
	} {
		var refused *Error
		if _, err := e.PatchConfig(ctx, p, bad); !errors.As(err, &refused) || refused.Fields[field] == "" {
			t.Errorf("%s: %v", field, err)
		}
	}
	if config, err = e.PatchConfig(ctx, p, ConfigPatch{MaxScans: new(4), MaxRuns: new(3), PreviewHours: new(6)}); err != nil {
		t.Fatal(err)
	}
	if config.MaxScans != 4 || config.MaxRuns != 3 || config.PreviewHours != 6 || e.PreviewLimit() != 6*time.Hour {
		t.Fatalf("%+v", config)
	}
	// A change of something else leaves them as they are.
	paused := true
	if config, err = e.PatchConfig(ctx, p, ConfigPatch{SchedulesPaused: &paused}); err != nil || config.MaxRuns != 3 || e.maxRuns() != 3 {
		t.Fatalf("%+v %v", config, err)
	}
}
