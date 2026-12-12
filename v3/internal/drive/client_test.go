package drive

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/model"
)

func TestDownloadHTMLClassificationAndIdleDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stall") {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<h1>legitimate HTML file</h1>")
	}))
	defer server.Close()
	client := &Client{HTTP: server.Client(), BaseURL: server.URL, Token: func(context.Context) (string, error) { return "fixture", nil }, StallTimeout: 20 * time.Millisecond}
	body, err := client.Open(context.Background(), File{ID: "html", MIME: "text/html"})
	if err != nil {
		t.Fatal(err)
	}
	value, err := io.ReadAll(body)
	body.Close()
	if err != nil || !strings.Contains(string(value), "legitimate") {
		t.Fatal("a real Drive HTML file was refused")
	}
	if _, err = client.Open(context.Background(), File{ID: "html", MIME: "application/zip"}); err == nil {
		t.Fatal("unexpected HTML accepted as a zip")
	}
	body, err = client.Open(context.Background(), File{ID: "stall", MIME: "application/octet-stream"})
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if _, err = io.ReadAll(body); err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("stalled stream did not end: %v", err)
	}
}
func TestLongRetryDelayResourceKeyAndSingleForcedRefresh(t *testing.T) {
	var requests atomic.Int32
	var mode atomic.Value
	mode.Store("retry")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if mode.Load().(string) == "retry" {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(429)
			return
		}
		if mode.Load().(string) == "list" {
			if r.Header.Get("X-Goog-Drive-Resource-Keys") != "root/key123" {
				t.Error("folder resource key header missing")
			}
			io.WriteString(w, `{"files":[]}`)
			return
		}
		if r.Header.Get("Authorization") == "Bearer old" {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, `{"id":"root","name":"Root","mimeType":"application/vnd.google-apps.folder"}`)
	}))
	defer server.Close()
	client := &Client{HTTP: server.Client(), BaseURL: server.URL, Token: func(context.Context) (string, error) { return "old", nil }, Sleep: func(context.Context, time.Duration) error {
		t.Error("retried before the provider's requested delay")
		return nil
	}}
	if _, err := client.Metadata(context.Background(), "root", ""); err == nil || requests.Load() != 1 {
		t.Fatal("long Retry-After did not fail closed")
	}
	mode.Store("list")
	if _, err := client.Children(context.Background(), "root", "key123"); err != nil {
		t.Fatal(err)
	}
	mode.Store("refresh")
	forced := 0
	client.ForceToken = func(context.Context) (string, error) { forced++; return "new", nil }
	if _, err := client.Metadata(context.Background(), "root", ""); err != nil || forced != 1 {
		t.Fatalf("401 refresh: %d %v", forced, err)
	}
}

type filterSource struct{}

func (filterSource) Metadata(context.Context, string, string) (File, error) {
	return File{ID: "root", Name: "Root", MIME: FolderMIME}, nil
}
func (filterSource) Children(_ context.Context, id, key string) ([]File, error) {
	if id == "root" {
		return []File{{ID: "folder", Name: "Thing", MIME: FolderMIME}, {ID: "file", Name: "Thing", MIME: "application/octet-stream", Size: "1"}}, nil
	}
	return []File{{ID: "inside", Name: "one.zip", MIME: "application/zip", Size: "1"}}, nil
}
func (filterSource) Open(context.Context, File) (io.ReadCloser, error) {
	return nil, errors.New("planner must not download")
}
func TestFileFiltersCanClearFolderFileCollision(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	plan, err := PlanDrive(context.Background(), filterSource{}, root, model.JobDraft{RelativeDestination: "models", Include: []string{"*.zip"}, Compare: model.Compare{Mode: "changed"}}, "root", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Errors) != 0 || len(plan.Copies) != 1 || plan.Copies[0].RelativePath != "models/Thing/one.zip" || plan.Filtered != 1 {
		t.Fatalf("filters did not precede conflicts: %+v", plan)
	}
}
