package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/model"
)

func TestAWebRunShowsWhatIsComingIn(t *testing.T) {
	e, owner, job, f, _ := setupWeb(t)
	const phase, file = "Downloading file 1 of 2 · 12.0 MB", "models/Site/2026-12/Model/model.stl"
	f.midway = func() {
		last := ""
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			runs, err := e.ListRuns(context.Background(), owner, job.ID, "running", 0, 1)
			if err != nil || len(runs.Items) != 1 || runs.Items[0].Progress == nil {
				continue
			}
			progress := runs.Items[0].Progress
			if progress.Phase == phase && progress.RelativePath == file {
				return
			}
			last = progress.Phase + " " + progress.RelativePath
		}
		t.Errorf("the run showed %q", last)
	}
	if result := webRun(t, e, owner, webPreview(t, e, owner, job, "web-live-progress")); result.State != "succeeded" || result.Files != 2 {
		t.Fatalf("%+v", result)
	}
}

func TestAStoppedWebTaskSaysWhy(t *testing.T) {
	e, owner, job, f, _ := setupWeb(t)
	proposal := webPreview(t, e, owner, job, "web-stopped-run")
	f.mu.Lock()
	f.stops = "The page at https://site.example.test/secret crashed"
	f.mu.Unlock()
	result := webRun(t, e, owner, proposal)
	if result.State != "failed" || !strings.Contains(result.Error, "did not finish: The page at <redacted URL> crashed. Finished items") {
		t.Fatalf("%s: %q", result.State, result.Error)
	}
	_, err := e.Preview(context.Background(), owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "web-stopped-preview"})
	if err == nil || !strings.Contains(err.Error(), "this preview: The page at <redacted URL> crashed.") {
		t.Fatal(err)
	}
}

func TestWebActivity(t *testing.T) {
	progress := browserworker.Event{Type: browserworker.EventProgress, File: 2, FileCount: 3}
	for want, change := range map[string]func(*browserworker.Event){
		"Waiting for the site to start file 2 of 3": func(*browserworker.Event) {},
		"Downloading file 2 of 3 · 500 KB":          func(e *browserworker.Event) { e.Filename, e.Bytes = "a.zip", 500<<10 },
		"Downloading file 2 of 3 · 1.5 MB":          func(e *browserworker.Event) { e.Filename, e.Bytes = "a.zip", 3<<19 },
		"Pausing 30 seconds": func(e *browserworker.Event) {
			*e = browserworker.Event{Type: browserworker.EventPhase, Phase: "pausing", Seconds: 30}
		},
		"Checking sign-in": func(e *browserworker.Event) {
			*e = browserworker.Event{Type: browserworker.EventPhase, Phase: "checking sign-in"}
		},
	} {
		event := progress
		change(&event)
		if got := webActivity(event); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
