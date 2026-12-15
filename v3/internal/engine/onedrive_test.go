package engine

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// microsoft answers for the sign-in, Graph and a download server, without a network.
type microsoft struct {
	mu       sync.Mutex
	renewals int
	refuse   bool
	damaged  bool
	last     string // the refresh token that is valid now
}

func (m *microsoft) RoundTrip(r *http.Request) (*http.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	answer := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	if r.URL.Host == "login.microsoftonline.com" {
		if !strings.HasPrefix(r.URL.Path, "/consumers/") || r.ParseForm() != nil || r.PostForm.Get("client_secret") != "the-secret-value" {
			return answer(401, `{"error":"invalid_client"}`)
		}
		if r.PostForm.Get("grant_type") == "refresh_token" {
			if m.refuse || r.PostForm.Get("refresh_token") != m.last {
				return answer(400, `{"error":"invalid_grant"}`)
			}
			m.renewals++
		} else if r.PostForm.Get("code") != "good-code" || r.PostForm.Get("code_verifier") == "" {
			return answer(400, `{"error":"invalid_grant"}`)
		}
		m.last = "refresh-" + string(rune('a'+m.renewals))
		// Expires at once, so every use has to renew with the newest refresh token.
		return answer(200, `{"access_token":"access","token_type":"Bearer","expires_in":1,"scope":"Files.Read.All","refresh_token":"`+m.last+`"}`)
	}
	if r.Header.Get("Authorization") != "Bearer access" {
		return answer(401, `{}`)
	}
	switch r.URL.Path {
	case "/v1.0/me/drive":
		return answer(200, `{"id":"ABC123","owner":{"user":{"displayName":"Pilot"}}}`)
	case "/v1.0/drives/abc123/items/ABC123!7":
		return answer(200, `{"id":"ABC123!7","name":"Models","folder":{},"parentReference":{"driveId":"abc123"}}`)
	case "/v1.0/drives/abc123/items/ABC123!7/children":
		return answer(200, `{"value":[{"id":"ABC123!8","name":"part.stl","size":1,"file":{"hashes":{"quickXorHash":"SgAAAAAAAAAAAAAAAQAAAAAAAAA="}},"fileSystemInfo":{"lastModifiedDateTime":"2026-12-01T10:00:00Z"},"parentReference":{"driveId":"abc123"}}]}`)
	case "/v1.0/drives/abc123/items/ABC123!8/content":
		if m.damaged {
			return answer(200, "K")
		}
		return answer(200, "J")
	}
	return answer(404, `{}`)
}

func TestOneDriveFromSignInToVerifiedFile(t *testing.T) {
	e, owner := testEngine(t)
	ctx := context.Background()
	service := &microsoft{}
	e.Options.OneDriveHTTP = &http.Client{Transport: service}
	config := GoogleConfigInput{ClientID: "11111111-2222-3333-4444-555555555555", ClientSecret: "the-secret-value", RedirectURL: "https://filebridge.example" + OneDriveCallback}

	for name, change := range map[string]func(*GoogleConfigInput){
		"not a client ID":      func(c *GoogleConfigInput) { c.ClientID = "abc" },
		"the secret's own ID":  func(c *GoogleConfigInput) { c.ClientSecret = config.ClientID },
		"Google's address":     func(c *GoogleConfigInput) { c.RedirectURL = "https://filebridge.example/api/v1/oauth/google/callback" },
		"another installation": func(c *GoogleConfigInput) { c.RedirectURL = "https://other.example" + OneDriveCallback },
		"no secret at all":     func(c *GoogleConfigInput) { c.ClientSecret = "" },
	} {
		bad := config
		change(&bad)
		if _, err := e.SaveOneDriveConfig(ctx, owner, bad); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if saved, err := e.SaveOneDriveConfig(ctx, owner, config); err != nil || !saved.ClientSecretSet {
		t.Fatal(saved, err)
	}
	start, err := e.ConnectOneDrive(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	address, _ := url.Parse(start.URL)
	if query := address.Query(); address.Host != "login.microsoftonline.com" || query.Get("code_challenge") == "" || strings.Contains(strings.ToLower(query.Get("scope")), "write") || !strings.Contains(query.Get("scope"), "offline_access") {
		t.Fatal("sign-in address: ", start.URL)
	}
	state := address.Query().Get("state")
	if err = e.CompleteOneDrive(ctx, state, "good-code", "another-browser"); err == nil {
		t.Fatal("finished in another browser")
	}
	if err = e.CompleteOneDrive(ctx, state, "good-code", start.BrowserBinding); err != nil {
		t.Fatal(err)
	}
	if err = e.CompleteOneDrive(ctx, state, "good-code", start.BrowserBinding); err == nil {
		t.Fatal("one sign-in was used twice")
	}

	draft := draftJob()
	draft.Provider, draft.SourceURL, draft.RelativeDestination, draft.AllowedHosts = "onedrive", "https://onedrive.live.com/?id=ABC123%217&cid=ABC123", "models", nil
	job, err := e.SaveJob(ctx, owner, "", 0, draft)
	if err != nil || job.AllowedHosts == nil {
		t.Fatal(job, err)
	}
	if job, err = e.GetJob(ctx, owner, job.ID); err != nil || job.NeedsLogin {
		t.Fatal("a connected OneDrive job asks for a sign-in", err)
	}
	runJob := func(request string) model.RunDetail {
		t.Helper()
		run, err := e.RunJob(ctx, owner, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: request})
		if err != nil {
			t.Fatal(err)
		}
		e.execute(ctx, run.ID)
		finished, err := e.GetRun(ctx, owner, run.ID, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		return finished
	}
	target := filepath.Join(e.Options.Roots[0].Path, "models", "part.stl")
	service.damaged = true
	if run := runJob("onedrive-damaged-file"); run.State != "failed" || run.Files != 0 {
		t.Fatalf("a damaged download was accepted: %+v", run)
	}
	if _, err = os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a damaged file was kept", err)
	}
	service.damaged = false
	if run := runJob("onedrive-first-run"); run.State != "succeeded" || run.Files != 1 {
		t.Fatalf("run: %+v", run)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "J" {
		t.Fatalf("file: %q %v", data, err)
	}
	if run := runJob("onedrive-second-run"); run.State != "succeeded" || run.Files != 0 {
		t.Fatalf("an unchanged file was downloaded again: %+v", run)
	}
	if service.renewals < 3 {
		t.Fatal("the sign-in was not renewed with the newest token", service.renewals)
	}

	service.refuse = true
	var failure *Error
	if _, err = e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "onedrive-signed-out"}); !errors.As(err, &failure) || failure.Code != "needs_login" {
		t.Fatal("an ended sign-in was reported as", err)
	}
	inbox, err := e.Inbox(ctx, owner)
	if err != nil || len(inbox.SignIns) != 1 || inbox.SignIns[0].ID != oneDriveID {
		t.Fatalf("the Inbox does not ask for a OneDrive sign-in: %+v %v", inbox.SignIns, err)
	}
	if err = e.DisconnectOneDrive(ctx, owner); err != nil {
		t.Fatal(err)
	}
	row, err := e.State.Get(ctx, "account", oneDriveID)
	if err != nil {
		t.Fatal(err)
	}
	if saved, err := store.Decode[googleAccount](row); err != nil || saved.Token != nil || saved.View.State != "disconnected" {
		t.Fatal("the sign-in was kept after disconnecting", err)
	}
}
