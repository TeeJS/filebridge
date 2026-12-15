package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
)

// slowSource hangs while listing until its request is cancelled or it is told to fail.
type slowSource struct {
	lists   atomic.Int32
	entered chan struct{}
	fail    chan struct{}
}

func (s *slowSource) Metadata(_ context.Context, id, _ string) (drive.File, error) {
	return drive.File{ID: id, Name: "Drop", MIME: drive.FolderMIME}, nil
}
func (s *slowSource) Children(ctx context.Context, _, _ string) ([]drive.File, error) {
	s.lists.Add(1)
	s.entered <- struct{}{}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.fail:
		return nil, &drive.Error{Code: "needs_login", Message: "Connect Google Drive in Accounts."}
	}
}
func (*slowSource) Open(context.Context, drive.File) (io.ReadCloser, error) {
	return nil, errors.New("nothing is downloaded")
}

func TestDroppedRunKeepsItsOutcomeForTheRepeat(t *testing.T) {
	for _, outcome := range []string{"cancelled", "needs_login"} {
		t.Run(outcome, func(t *testing.T) {
			e, owner, server, token := testServer(t)
			source := &slowSource{entered: make(chan struct{}, 4), fail: make(chan struct{})}
			e.Options.DriveSource = source
			job, err := e.SaveJob(context.Background(), owner, "", 0, jobDraft("One", true))
			if err != nil {
				t.Fatal(err)
			}
			path := "/api/v1/jobs/" + job.ID
			const body = `{"expectedRevision":1,"requestId":"dropped-run-request"}`
			active := func() int {
				status, data, _ := call(t, server, token, "GET", "/api/v1/previews/active", nil, "")
				var list []model.PreviewActivity
				if err := json.Unmarshal(data, &list); err != nil || status != 200 {
					t.Fatalf("active previews: %d %s", status, data)
				}
				return len(list)
			}

			dropped, drop := context.WithCancel(context.Background())
			defer drop()
			request, err := http.NewRequestWithContext(dropped, "POST", server.URL+path+"/runs", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set("Content-Type", "application/json")
			gone := make(chan struct{})
			go func() {
				defer close(gone)
				if response, err := http.DefaultClient.Do(request); err == nil {
					response.Body.Close()
				}
			}()
			select {
			case <-source.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("planning did not start")
			}
			drop()
			<-gone
			time.Sleep(200 * time.Millisecond) // let the server notice the closed connection
			if active() != 1 {
				t.Fatal("planning ended with its request")
			}
			if outcome == "cancelled" {
				if status, data, _ := call(t, server, token, "POST", path+"/preview/cancel", map[string]any{}, ""); status != 200 {
					t.Fatalf("cancel: %d %s", status, data)
				}
			} else {
				close(source.fail)
			}
			for deadline := time.Now().Add(5 * time.Second); active() != 0; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("planning did not end")
				}
			}
			time.Sleep(50 * time.Millisecond)
			status, data, _ := call(t, server, token, "POST", path+"/runs", body, "")
			if status != 409 || !strings.Contains(string(data), `"`+outcome+`"`) {
				t.Fatalf("repeat: %d %s", status, data)
			}
			if lists := source.lists.Load(); lists != 1 {
				t.Fatalf("the repeat scanned the source again (%d scans)", lists)
			}
		})
	}
}
