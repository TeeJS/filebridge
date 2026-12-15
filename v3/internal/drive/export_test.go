package drive

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/model"
)

const docMIME = "application/vnd.google-apps."

func TestGoogleDocumentsAreSavedAsFilesAndComparedByDate(t *testing.T) {
	directory, edited := t.TempDir(), time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	doc := func(id, name, kind string) File {
		// Drive reports a size for documents. It is not the size of the file.
		return File{ID: id, Name: name, MIME: docMIME + kind, Size: "1024", Modified: edited.Format(time.RFC3339)}
	}
	source := tree{"root": {
		doc("a", "Assembly Guide v1.2", "document"), doc("b", "Parts", "spreadsheet"), doc("c", "Show.PDF", "presentation"),
		doc("d", "Plan", "drawing"), doc("e", "Survey", "form"), doc("f", "Private notes", "document"),
	}}
	plan := func(job model.JobDraft) (string, Plan) {
		t.Helper()
		root, err := os.OpenRoot(directory)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		job.RelativeDestination, job.Exclude = "guides", []string{"Private notes"}
		result, err := PlanDrive(context.Background(), source, root, job, "root", "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, copy := range result.Copies {
			names = append(names, filepath.Base(copy.RelativePath))
		}
		return strings.Join(names, ", "), result
	}
	// Comparing by size and content must not matter for these.
	job := model.JobDraft{ExportGoogle: true, Compare: model.Compare{Mode: "changed", Size: true, Content: true}}

	got, result := plan(job)
	if got != "Assembly Guide v1.2.pdf, Parts.xlsx, Plan.pdf, Show.PDF" || result.Filtered != 1 || len(result.Errors) != 0 {
		t.Fatal(got, result.Filtered, result.Errors)
	}
	if len(result.Skips) != 1 || result.Skips[0].Path != "Survey" || result.Counts().Bytes != nil {
		t.Fatal(result.Skips, result.Counts())
	}
	if result.Copies[0].File.Export != "application/pdf" || result.Copies[0].File.Size != "" {
		t.Fatalf("%+v", result.Copies[0].File)
	}

	if err := os.Mkdir(filepath.Join(directory, "guides"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, copy := range result.Copies {
		name := filepath.Join(directory, filepath.FromSlash(copy.RelativePath))
		if err := os.WriteFile(name, []byte("any size"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(name, edited, edited); err != nil {
			t.Fatal(err)
		}
	}
	if got, result = plan(job); got != "" || result.Unchanged != 4 {
		t.Fatal("saved documents were downloaded again: ", got, result.Unchanged)
	}
	source["root"][0].Modified = edited.Add(time.Hour).Format(time.RFC3339)
	if got, _ = plan(job); got != "Assembly Guide v1.2.pdf" {
		t.Fatal("an edited document was missed: ", got)
	}

	job.ExportGoogle = false
	if got, result = plan(job); got != "" || len(result.Skips) != 6 || len(result.Errors) != 0 {
		t.Fatal("documents were not skipped: ", got, result.Skips, result.Errors)
	}
}

func TestExportRequest(t *testing.T) {
	tooLarge := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tooLarge {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"error":{"errors":[{"reason":"exportSizeLimitExceeded"}]}}`)
			return
		}
		if r.URL.Path != "/doc1/export" || r.URL.Query().Get("mimeType") != "application/pdf" || r.URL.Query().Has("alt") {
			t.Error("request: ", r.URL)
		}
		io.WriteString(w, "%PDF-1.7")
	}))
	defer server.Close()
	client := &Client{HTTP: server.Client(), BaseURL: server.URL, Token: func(context.Context) (string, error) { return "token", nil }}
	file := exported(File{ID: "doc1", Name: "Guide", MIME: docMIME + "document"})
	body, err := client.Open(context.Background(), file)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(body)
	body.Close()
	if err != nil || string(data) != "%PDF-1.7" {
		t.Fatal(string(data), err)
	}
	tooLarge = true
	var refused *Error
	if _, err = client.Open(context.Background(), file); !errors.As(err, &refused) || refused.Code != ExportTooLarge {
		t.Fatal(err)
	}
}
