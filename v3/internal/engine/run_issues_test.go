package engine

import (
	"context"
	"fmt"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
)

// twins holds one good file, and a file and a folder that would get the same name.
type twins struct{ *fakeSource }

func (s twins) Children(context.Context, string, string) ([]drive.File, error) {
	first, second := s.file, s.file
	first.ID, first.Name = "two", "same.stl"
	second.ID, second.Name, second.MIME = "three", "Same.stl", drive.FolderMIME
	return []drive.File{s.file, first, second}, nil
}

func TestARunSaysWhatWasLeftOutAndWhy(t *testing.T) {
	e, owner, job, source := setupRun(t, true)
	e.Options.DriveSource = twins{source}
	ctx := context.Background()
	run, err := e.RunJob(ctx, owner, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "twins-run"})
	if err != nil {
		t.Fatal(err)
	}
	e.execute(ctx, run.ID)
	detail, err := e.GetRun(ctx, owner, run.ID, 0, 50)
	if err != nil || detail.State != "failed" || detail.Files != 1 {
		t.Fatalf("%+v %v", detail, err)
	}
	if len(detail.Issues) != 1 || detail.Issues[0].Path == "" || detail.Issues[0].Code != "conflict" || detail.Issues[0].Message == "" {
		t.Fatalf("issues: %+v", detail.Issues)
	}
}

func TestFailedFilesComeFirstOnEveryPage(t *testing.T) {
	e, owner, job, _ := setupRun(t, true)
	ctx := context.Background()
	run, err := e.RunJob(ctx, owner, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "pages-run"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 7 {
		state := "downloaded"
		if i == 1 || i == 3 || i == 4 {
			state = "failed"
		}
		if err = e.recordOutcome(ctx, run.ID, model.FileOutcome{RelativePath: fmt.Sprint(i), State: state}); err != nil {
			t.Fatal(err)
		}
	}
	got, seen := "", map[string]bool{}
	for offset := 0; offset < 8; offset += 2 {
		page, err := e.GetRun(ctx, owner, run.ID, offset, 2)
		if err != nil || page.Outcomes.Total != 7 {
			t.Fatal(page.Outcomes.Total, err)
		}
		for _, outcome := range page.Outcomes.Items {
			got += outcome.State[:1]
			seen[outcome.RelativePath] = true
		}
	}
	if got != "fffdddd" || len(seen) != 7 {
		t.Fatal(got, seen)
	}
}
