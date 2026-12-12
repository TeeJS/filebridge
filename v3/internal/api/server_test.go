package api

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func testServer(t *testing.T) (*engine.Engine, auth.Principal, *httptest.Server, string) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	key := make([]byte, 32)
	rand.Read(key)
	stateDir := filepath.Join(base, "state3")
	state, err := store.Open(ctx, stateDir, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	dest := filepath.Join(base, "destination")
	if err = os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("a", 64)
	e, err := engine.New(ctx, state, engine.Options{ManagementToken: token, DataDirectory: stateDir, Roots: []model.Root{{ID: "pilot", Path: dest}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	owner, err := e.Auth.Authenticate(ctx, "Bearer "+token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.EnrollRoot(ctx, owner, "pilot", "pilot", false); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(New(e, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<!doctype html><title>FileBridge</title>")}}))
	t.Cleanup(server.Close)
	return e, owner, server, token
}
func call(t *testing.T, server *httptest.Server, token, method, path string, body any, origin string) (int, []byte, http.Header) {
	t.Helper()
	var content io.Reader
	if body != nil {
		if text, ok := body.(string); ok {
			content = strings.NewReader(text)
		} else {
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			content = strings.NewReader(string(data))
		}
	}
	r, err := http.NewRequest(method, server.URL+path, content)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, data, response.Header
}
func jobDraft(name string, enabled bool) model.JobDraft {
	return model.JobDraft{Name: name, Provider: "drive", SourceURL: "https://drive.google.com/drive/folders/example123", DestinationRootID: "pilot", RelativeDestination: "models", Enabled: enabled}
}

func TestAPIAuthOriginStrictJSONAndEmptyContract(t *testing.T) {
	_, _, server, token := testServer(t)
	for _, path := range []string{"/api/v1/jobs", "/api/v1/inbox", "/api/v1/accounts", "/api/v1/config", "/api/v1/credentials", "/api/v1/events"} {
		status, _, _ := call(t, server, "", "GET", path, nil, "")
		if status != 401 {
			t.Fatalf("%s unauthenticated: %d", path, status)
		}
	}
	status, _, headers := call(t, server, "", "GET", "/api/v1/health", nil, "")
	if status != 200 || headers.Get("Cache-Control") != "no-store" {
		t.Fatal("bad health policy")
	}
	status, body, _ := call(t, server, token, "GET", "/api/v1/inbox", nil, "")
	if status != 200 || strings.Contains(string(body), "null") {
		t.Fatalf("empty inbox: %d %s", status, body)
	}
	status, _, _ = call(t, server, token, "POST", "/api/v1/jobs", jobDraft("Pilot", true), "https://evil.example")
	if status != 403 {
		t.Fatal("cross-origin mutation accepted")
	}
	status, body, _ = call(t, server, token, "POST", "/api/v1/jobs", `{"unknown":true}`, server.URL)
	if status != 400 {
		t.Fatalf("unknown fields accepted: %d %s", status, body)
	}
	status, _, _ = call(t, server, token, "POST", "/api/v1/jobs", strings.Repeat(" ", 1<<20)+"{}", server.URL)
	if status != 400 {
		t.Fatal("oversize body accepted")
	}
	status, body, _ = call(t, server, token, "POST", "/api/v1/jobs", jobDraft("Pilot", true), server.URL)
	if status != 200 {
		t.Fatalf("create: %d %s", status, body)
	}
	var job model.Job
	json.Unmarshal(body, &job)
	status, _, _ = call(t, server, token, "PUT", "/api/v1/jobs/"+job.ID, map[string]any{"expectedRevision": 0, "job": jobDraft("Stale", true)}, server.URL)
	if status != 409 {
		t.Fatal("stale API update accepted")
	}
	status, body, _ = call(t, server, "", "GET", "/jobs", nil, "")
	if status != 200 || !strings.Contains(string(body), "<!doctype html>") {
		t.Fatal("SPA route did not serve embedded UI")
	}
}
func TestAPIFilteredPagingAndScopedConfig(t *testing.T) {
	e, owner, server, token := testServer(t)
	ctx := context.Background()
	jobs := []model.Job{}
	for i := 0; i < 5; i++ {
		job, err := e.SaveJob(ctx, owner, "", 0, jobDraft("Pilot", i%2 == 0))
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}
	status, body, _ := call(t, server, token, "GET", "/api/v1/jobs?enabled=true&offset=1&limit=1", nil, "")
	var page model.Page[model.Job]
	json.Unmarshal(body, &page)
	if status != 200 || page.Total != 3 || len(page.Items) != 1 || page.Offset != 1 {
		t.Fatalf("filter/page: %d %s", status, body)
	}
	created, err := e.CreateCredential(ctx, owner, engine.CredentialDraft{Name: "Reader", Scopes: []string{"jobs:read"}, JobIDs: []string{jobs[0].ID}})
	if err != nil {
		t.Fatal(err)
	}
	status, body, _ = call(t, server, created.Token, "GET", "/api/v1/jobs", nil, "")
	json.Unmarshal(body, &page)
	if status != 200 || page.Total != 1 || page.Items[0].ID != jobs[0].ID || !page.Items[0].SourceURLRedacted || strings.Contains(string(body), "example123") {
		t.Fatalf("scope leak: %d %s", status, body)
	}
	status, body, _ = call(t, server, created.Token, "GET", "/api/v1/config", nil, "")
	var config model.Config
	json.Unmarshal(body, &config)
	// A scoped token is told nothing about the destination roots.
	if status != 200 || len(config.Roots) != 0 || config.Google.ClientID != "" {
		t.Fatalf("config leaked owner details: %d %s", status, body)
	}
	status, _, _ = call(t, server, created.Token, "POST", "/api/v1/jobs", jobDraft("Denied", true), server.URL)
	if status != 403 {
		t.Fatal("viewer wrote through REST")
	}
}
func TestSSEFiltersJobIdentifiers(t *testing.T) {
	e, owner, server, _ := testServer(t)
	ctx := context.Background()
	one, err := e.SaveJob(ctx, owner, "", 0, jobDraft("One", true))
	if err != nil {
		t.Fatal(err)
	}
	two, err := e.SaveJob(ctx, owner, "", 0, jobDraft("Two", true))
	if err != nil {
		t.Fatal(err)
	}
	created, err := e.CreateCredential(ctx, owner, engine.CredentialDraft{Name: "Read one", Scopes: []string{"jobs:read"}, JobIDs: []string{one.ID}})
	if err != nil {
		t.Fatal(err)
	}
	streamCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(streamCtx, "GET", server.URL+"/api/v1/events", nil)
	request.Header.Set("Authorization", "Bearer "+created.Token)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal(response.StatusCode)
	}
	e.Events.Publish(events.Change{Kind: "job", ID: two.ID, JobID: two.ID})
	e.Events.Publish(events.Change{Kind: "job", ID: one.ID, JobID: one.ID})
	reader := bufio.NewReader(response.Body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(line, two.ID) {
			t.Fatal("SSE leaked another job ID")
		}
		if strings.HasPrefix(line, "data: ") {
			if !strings.Contains(line, one.ID) {
				t.Fatalf("wrong event %s", line)
			}
			break
		}
	}
}
func TestOAuthConnectCookieContainsNoAPIToken(t *testing.T) {
	e, owner, server, token := testServer(t)
	_, err := e.SaveGoogleConfig(context.Background(), owner, engine.GoogleConfigInput{ClientID: "pilot.apps.googleusercontent.com", ClientSecret: "secret", RedirectURL: "https://filebridge.example/api/v1/oauth/google/callback"})
	if err != nil {
		t.Fatal(err)
	}
	status, body, headers := call(t, server, token, "POST", "/api/v1/accounts/google/connect", map[string]any{}, server.URL)
	if status != 200 {
		t.Fatalf("connect: %d %s", status, body)
	}
	response := http.Response{Header: headers}
	cookies := response.Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Path != callbackPath || cookies[0].Value == token {
		t.Fatalf("bad correlation cookie: %+v", cookies)
	}
	if strings.Contains(string(body), cookies[0].Value) || strings.Contains(string(body), "secret") {
		t.Fatal("connect body exposed a private value")
	}
	client := *server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	result, err := client.Get(server.URL + callbackPath + "?state=anything&code=anything")
	if err != nil {
		t.Fatal(err)
	}
	defer result.Body.Close()
	if result.StatusCode != 303 || result.Header.Get("Location") != "/accounts?googleError=browser_mismatch" {
		t.Fatal("callback without browser binding did not show an actionable result")
	}
}

func TestPreAuthLockoutAndCanonicalHost(t *testing.T) {
	e, _, server, token := testServer(t)
	for i := 0; i < 20; i++ {
		call(t, server, "wrong", "GET", "/api/v1/session", nil, "")
	}
	status, _, _ := call(t, server, token, "GET", "/api/v1/session", nil, "")
	if status != 429 {
		t.Fatal("guesses were still evaluated after the host was blocked")
	}
	request := httptest.NewRequest("GET", "http://attacker.example/api/v1/health", nil)
	recorder := httptest.NewRecorder()
	server.Config.Handler.ServeHTTP(recorder, request)
	if recorder.Code != 403 {
		t.Fatal("DNS-rebinding host accepted")
	}
	e.Options.PublicURL = "https://filebridge.example"
	request = httptest.NewRequest("GET", "http://192.168.1.10:17331/api/v1/health", nil)
	recorder = httptest.NewRecorder()
	server.Config.Handler.ServeHTTP(recorder, request)
	if recorder.Code != 403 {
		t.Fatal("direct LAN host served the HTTPS-proxy app")
	}
	request = httptest.NewRequest("GET", "http://filebridge.example/api/v1/health", nil)
	recorder = httptest.NewRecorder()
	server.Config.Handler.ServeHTTP(recorder, request)
	if recorder.Code != 200 {
		t.Fatal("canonical proxy Host was refused")
	}
}
