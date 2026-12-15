package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
)

// gatedSource holds every scan until the test lets one go.
type gatedSource struct {
	*fakeSource
	entered chan struct{}
	gate    chan struct{}
}

func (s *gatedSource) Children(ctx context.Context, _, _ string) ([]drive.File, error) {
	s.entered <- struct{}{}
	select {
	case <-s.gate:
		return []drive.File{s.file}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestFurtherPreviewsWaitTheirTurn(t *testing.T) {
	e, owner, first, fake := setupRun(t, false)
	ctx := context.Background()
	source := &gatedSource{fakeSource: fake, entered: make(chan struct{}, 10), gate: make(chan struct{})}
	e.Options.DriveSource = source
	jobs := []model.Job{first}
	for i := 1; i < 5; i++ {
		draft := first.JobDraft
		draft.Name = fmt.Sprintf("Job %d", i)
		job, err := e.SaveJob(ctx, owner, "", 0, draft)
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}
	results := make([]chan error, len(jobs))
	start := func(i int) {
		results[i] = make(chan error, 1)
		go func() {
			_, err := e.Preview(ctx, owner, jobs[i].ID, model.PreviewRequest{ExpectedRevision: jobs[i].Revision, RequestID: fmt.Sprintf("in-line-%d", i)})
			results[i] <- err
		}()
	}
	// state counts the visible previews and returns the names of those in line.
	state := func() (working int, waiting []string) {
		active, err := e.ActivePreviews(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		for _, preview := range active {
			if preview.Waiting {
				waiting = append(waiting, preview.JobName)
			} else {
				working++
			}
		}
		return
	}
	until := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				working, waiting := state()
				t.Fatalf("%s: %d working, waiting %v", what, working, waiting)
			}
		}
	}
	answer := func(i int) error {
		t.Helper()
		select {
		case err := <-results[i]:
			return err
		case <-time.After(5 * time.Second):
			t.Fatalf("preview %d gave no answer", i)
			return nil
		}
	}

	for i := range jobs {
		start(i)
		until("starting", func() bool { working, waiting := state(); return working+len(waiting) == i+1 })
		if i < 2 {
			<-source.entered
		}
	}
	if working, waiting := state(); working != 2 || fmt.Sprint(waiting) != "[Job 2 Job 3 Job 4]" {
		t.Fatal(working, waiting)
	}

	// One that waits can't be asked for twice, and an agent does not slip in before it.
	var failure *Error
	if _, err := e.Preview(ctx, owner, jobs[3].ID, model.PreviewRequest{ExpectedRevision: 1, RequestID: "in-line-again"}); !errors.As(err, &failure) || failure.Code != "unavailable" {
		t.Fatal("the same job got in line twice", err)
	}
	agent, _ := testAgent(t, e, jobs[4].ID, "Agent")
	if _, err := e.beginPreview("agent-job", agent); err == nil {
		t.Fatal("an agent passed the line")
	}

	// Cancelling one in line leaves the order of the others alone.
	if err := e.CancelPreview(ctx, owner, jobs[2].ID); err != nil {
		t.Fatal(err)
	}
	if err := answer(2); !errors.As(err, &failure) || failure.Code != "cancelled" {
		t.Fatal("cancelling a waiting preview reported", err)
	}

	source.gate <- struct{}{}
	<-source.entered
	until("the next in line", func() bool {
		working, waiting := state()
		return working == 2 && fmt.Sprint(waiting) == "[Job 4]"
	})
	close(source.gate)
	for _, i := range []int{0, 1, 3, 4} {
		if err := answer(i); err != nil {
			t.Fatalf("preview %d: %v", i, err)
		}
	}
	if working, waiting := state(); working != 0 || len(waiting) != 0 || len(e.previewing) != 0 || len(e.previewLine) != 0 {
		t.Fatal("places were not given back", working, waiting)
	}
}
