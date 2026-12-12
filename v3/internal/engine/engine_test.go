package engine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func testEngine(t *testing.T) (*Engine, auth.Principal) {
	return testEngineEnrollment(t, true)
}
func testEngineEnrollment(t *testing.T, enroll bool) (*Engine, auth.Principal) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	key := make([]byte, 32)
	rand.Read(key)
	directory := filepath.Join(base, "state3")
	state, err := store.Open(ctx, directory, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	dest := filepath.Join(base, "destination")
	if err = os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("a", 64)
	e, err := New(ctx, state, Options{ManagementToken: token, DataDirectory: directory, PublicURL: "https://filebridge.example", Roots: []model.Root{{ID: "pilot", Path: dest}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	p, err := e.Auth.Authenticate(ctx, "Bearer "+token)
	if err != nil {
		t.Fatal(err)
	}
	if enroll {
		if _, err = e.EnrollRoot(ctx, p, "pilot", "pilot", false); err != nil {
			t.Fatal(err)
		}
	}
	return e, p
}
func draftJob() model.JobDraft {
	return model.JobDraft{Name: "Jawa pilot", Provider: "drive", SourceURL: "https://drive.google.com/drive/folders/example123", DestinationRootID: "pilot", RelativeDestination: "models/{yyyy}/{mm}", Enabled: true}
}
func TestJobRevisionIsolationAndReadScope(t *testing.T) {
	e, admin := testEngine(t)
	ctx := context.Background()
	job, err := e.SaveJob(ctx, admin, "", 0, draftJob())
	if err != nil {
		t.Fatal(err)
	}
	changed := draftJob()
	changed.Name = "New name"
	if _, err = e.SaveJob(ctx, admin, job.ID, 0, changed); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale update accepted: %v", err)
	}
	if _, err = e.SaveJob(ctx, admin, job.ID, 1, changed); err != nil {
		t.Fatal(err)
	}
	credential, token, err := e.Auth.Create(ctx, "Read one", []string{"jobs:read"}, []string{job.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.Auth.Authenticate(ctx, "Bearer "+token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.SaveJob(ctx, p, job.ID, 2, changed); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("viewer edited job: %v", err)
	}
	other, err := e.SaveJob(ctx, admin, "", 0, draftJob())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.GetJob(ctx, p, other.ID); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("scope escaped: %v", err)
	}
	list, err := e.ListJobs(ctx, p, 0, 50, "")
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("filtered jobs: %+v %v", list, err)
	}
	if err = e.Auth.Revoke(ctx, credential.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = e.ListJobs(ctx, p, 0, 50, ""); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("revoked credential remained usable: %v", err)
	}
	if err = e.DeleteJob(ctx, admin, job.ID, 2); err != nil {
		t.Fatal(err)
	}
	if _, err = e.GetJob(ctx, admin, job.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
}
func TestOAuthStateOneUsePKCEAndEncryptedRefresh(t *testing.T) {
	e, p := testEngine(t)
	ctx := context.Background()
	input := GoogleConfigInput{ClientID: "pilot.apps.googleusercontent.com", ClientSecret: "private-client-secret", RedirectURL: "https://filebridge.example/api/v1/oauth/google/callback"}
	if _, err := e.SaveGoogleConfig(ctx, p, input); err != nil {
		t.Fatal(err)
	}
	input.ClientSecret = ""
	if value, err := e.SaveGoogleConfig(ctx, p, input); err != nil || !value.ClientSecretSet {
		t.Fatalf("blank secret lost: %+v %v", value, err)
	}
	started, err := e.ConnectGoogle(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(started.URL)
	query := u.Query()
	if query.Get("code_challenge") == "" || query.Get("code_challenge_method") != "S256" || query.Get("access_type") != "offline" {
		t.Fatal("missing PKCE or offline request")
	}
	calls := 0
	e.Options.GoogleHTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "www.googleapis.com" {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"user":{"permissionId":"member-one","emailAddress":"member@example.test"}}`)), Request: req}, nil
		}
		calls++
		if req.URL.String() == "https://oauth2.googleapis.com/revoke" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}, Request: req}, nil
		}
		if req.URL.String() != "https://oauth2.googleapis.com/token" {
			t.Fatalf("unexpected OAuth target: %s", req.URL)
		}
		if err := req.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if calls == 1 && req.Form.Get("code_verifier") == "" {
			t.Fatal("exchange omitted verifier")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"access_token":"access-secret","refresh_token":"refresh-secret","token_type":"Bearer","expires_in":3600}`)), Request: req}, nil
	})}
	state := query.Get("state")
	if err = e.CompleteGoogle(ctx, state, "one-time-code", "wrong-browser"); err == nil {
		t.Fatal("callback from another browser accepted")
	}
	if err = e.CompleteGoogle(ctx, state, "one-time-code", started.BrowserBinding); err != nil {
		t.Fatal(err)
	}
	if err = e.CompleteGoogle(ctx, state, "one-time-code", started.BrowserBinding); err == nil {
		t.Fatal("state replay accepted")
	}
	if calls != 1 {
		t.Fatal("replayed callback exchanged a token")
	}
	before, _ := e.State.Get(ctx, "account", "google")
	token, err := e.GoogleAccessToken(ctx)
	if err != nil || token != "access-secret" {
		t.Fatalf("token: %q %v", token, err)
	}
	accounts, err := e.Accounts(ctx, p)
	after, _ := e.State.Get(ctx, "account", "google")
	if after.Version != before.Version {
		t.Fatal("a still-valid access token caused a database write")
	}
	if err != nil || len(accounts) != 1 || accounts[0].State != "connected" {
		t.Fatalf("accounts: %+v %v", accounts, err)
	}
	public, _ := json.Marshal(accounts)
	if strings.Contains(string(public), "secret") {
		t.Fatal("account view leaked a secret")
	}
	if err = e.DisconnectGoogle(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err = e.GoogleAccessToken(ctx); err == nil {
		t.Fatal("disconnected token still accessible")
	}
}
func TestOAuthExpiryAndClientChangeFailClosed(t *testing.T) {
	e, p := testEngine(t)
	ctx := context.Background()
	input := GoogleConfigInput{ClientID: "pilot.apps.googleusercontent.com", ClientSecret: "secret", RedirectURL: "https://filebridge.example/api/v1/oauth/google/callback"}
	if _, err := e.SaveGoogleConfig(ctx, p, input); err != nil {
		t.Fatal(err)
	}
	started, err := e.ConnectGoogle(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(started.URL)
	raw := u.Query().Get("state")
	r, err := e.State.Get(ctx, "oauth_state", auth.Hash(raw))
	if err != nil {
		t.Fatal(err)
	}
	value, err := store.Decode[oauthState](r)
	if err != nil {
		t.Fatal(err)
	}
	value.ExpiresAt = time.Now().Add(-time.Minute)
	next, _ := store.Encode(r.Kind, r.ID, value)
	if err = e.State.Update(ctx, func(tx *store.Tx) error { _, err := tx.Put(ctx, next, r.Version); return err }); err != nil {
		t.Fatal(err)
	}
	if err = e.CompleteGoogle(ctx, raw, "code", started.BrowserBinding); err == nil {
		t.Fatal("expired state accepted")
	}
	input.ClientID = "different.apps.googleusercontent.com"
	input.ClientSecret = ""
	if _, err = e.SaveGoogleConfig(ctx, p, input); err == nil {
		t.Fatal("new client reused old secret")
	}
}

func TestOAuthScopeAndIdentityCannotSilentlySwitch(t *testing.T) {
	e, p := testEngine(t)
	ctx := context.Background()
	input := GoogleConfigInput{ClientID: "pilot.apps.googleusercontent.com", ClientSecret: "secret", RedirectURL: "https://filebridge.example/api/v1/oauth/google/callback"}
	if _, err := e.SaveGoogleConfig(ctx, p, input); err != nil {
		t.Fatal(err)
	}
	granted, identity := "openid", "member-one"
	e.Options.GoogleHTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `{"access_token":"access","refresh_token":"refresh","token_type":"Bearer","expires_in":3600,"scope":"` + granted + `"}`
		if req.URL.Host == "www.googleapis.com" {
			body = `{"user":{"permissionId":"` + identity + `","emailAddress":"member@example.test"}}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	finish := func() error {
		started, err := e.ConnectGoogle(ctx, p)
		if err != nil {
			return err
		}
		u, _ := url.Parse(started.URL)
		return e.CompleteGoogle(ctx, u.Query().Get("state"), "code", started.BrowserBinding)
	}
	if err := finish(); err == nil {
		t.Fatal("connected without Drive scope")
	}
	granted = "https://www.googleapis.com/auth/drive.readonly"
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	identity = "member-two"
	if err := finish(); err == nil {
		t.Fatal("silently switched to another Drive account")
	}
	r, err := e.State.Get(ctx, "account", "google")
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := store.Decode[googleAccount](r)
	if saved.IdentityID != "member-one" {
		t.Fatal("original identity was replaced")
	}
	started, err := e.ConnectGoogle(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(started.URL)
	if err = e.DisconnectGoogle(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err = e.CompleteGoogle(ctx, u.Query().Get("state"), "code", started.BrowserBinding); err == nil {
		t.Fatal("disconnect left a usable pending OAuth state")
	}
}
