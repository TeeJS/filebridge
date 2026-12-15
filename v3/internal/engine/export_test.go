package engine

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
)

func TestADocumentTooLargeToExportDoesNotFailTheRun(t *testing.T) {
	e, owner, job, source := setupRun(t, true)
	ctx := context.Background()
	draft := job.JobDraft
	draft.ExportGoogle, draft.Compare = true, model.Compare{Mode: "changed", Time: true, Size: true}
	job, err := e.SaveJob(ctx, owner, job.ID, job.Revision, draft)
	if err != nil || !job.ExportGoogle {
		t.Fatal(job.ExportGoogle, err)
	}
	source.file = drive.File{ID: "doc", Name: "Guide", MIME: "application/vnd.google-apps.document", Size: "9", Modified: "2026-12-01T12:00:00Z"}
	run := func(request string) model.RunDetail {
		t.Helper()
		queued, err := e.RunJob(ctx, owner, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: request})
		if err != nil {
			t.Fatal(err)
		}
		e.execute(ctx, queued.ID)
		detail, err := e.GetRun(ctx, owner, queued.ID, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		return detail
	}
	source.open = func(context.Context) (io.ReadCloser, error) {
		return nil, &drive.Error{Code: drive.ExportTooLarge, Message: "too large"}
	}
	if got := run("export-too-large"); got.State != "succeeded" || got.Files != 0 || len(got.Outcomes.Items) != 1 || got.Outcomes.Items[0].State != "skipped" || got.Outcomes.Items[0].Message != "too large" {
		t.Fatalf("%+v", got)
	}
	source.open = nil
	if got := run("export-first"); got.State != "succeeded" || got.Files != 1 {
		t.Fatalf("%+v", got)
	}
	if data, err := os.ReadFile(filepath.Join(e.Options.Roots[0].Path, "models", "Guide.pdf")); err != nil || string(data) != "new" {
		t.Fatal(string(data), err)
	}
	if got := run("export-again"); got.State != "succeeded" || got.Files != 0 {
		t.Fatalf("the same document was saved again: %+v", got)
	}

	draft.Provider, draft.SourceURL = "web", "https://site.example.test/"
	draft.Defaults("UTC")
	if draft.ExportGoogle {
		t.Fatal("a web job kept a Google Drive setting")
	}
}
