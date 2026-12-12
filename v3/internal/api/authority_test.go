package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// serve sends one request straight to the handler with a chosen peer address, which a
// real client connection cannot fake.
func serve(handler http.Handler, method, target, peer, origin string) int {
	request := httptest.NewRequest(method, target, nil)
	request.RemoteAddr = peer
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Code
}

func TestLoopbackHostNeedsALoopbackPeer(t *testing.T) {
	e, _, server, _ := testServer(t)
	handler := server.Config.Handler
	const lan, local, local6 = "192.168.1.50:40000", "127.0.0.1:40000", "[::1]:40000"
	health := "/api/v1/health"

	cases := []struct {
		name   string
		public string
		target string
		peer   string
		want   int
	}{
		{"this machine by name", "", "http://localhost:17331" + health, local, 200},
		{"this machine by address", "", "http://127.0.0.1:17331" + health, local, 200},
		{"this machine over IPv6", "", "http://[::1]:17331" + health, local6, 200},
		{"IPv4 name, IPv6 peer", "", "http://localhost:17331" + health, local6, 200},
		// The bypass: a LAN client that simply names a loopback host.
		{"LAN client naming localhost", "", "http://localhost:17331" + health, lan, 403},
		{"LAN client naming 127.0.0.1", "", "http://127.0.0.1:17331" + health, lan, 403},
		{"LAN client naming ::1", "", "http://[::1]:17331" + health, lan, 403},
		{"LAN client naming localhost, no port", "", "http://localhost" + health, lan, 403},
		{"LAN client by its real address", "", "http://192.168.1.10:17331" + health, lan, 403},
		// With a public address configured the proxy is the only non-local way in.
		{"proxy with the public host", "https://filebridge.example", "http://filebridge.example" + health, lan, 200},
		{"LAN client naming localhost, proxy configured", "https://filebridge.example", "http://localhost:17331" + health, lan, 403},
		{"LAN client by address, proxy configured", "https://filebridge.example", "http://192.168.1.10:17331" + health, lan, 403},
		{"this machine, proxy configured", "https://filebridge.example", "http://localhost:17331" + health, local, 200},
		{"unparseable peer", "", "http://localhost:17331" + health, "not-an-address", 403},
	}
	for _, tc := range cases {
		e.Options.PublicURL = tc.public
		if got := serve(handler, "GET", tc.target, tc.peer, ""); got != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, got, tc.want)
		}
	}
	// The embedded UI is behind the same gate.
	e.Options.PublicURL = ""
	if got := serve(handler, "GET", "http://localhost:17331/jobs", lan, ""); got != 403 {
		t.Errorf("UI served to a LAN client naming localhost: %d", got)
	}
}

func TestLoopbackOriginRuleNeedsALoopbackPeer(t *testing.T) {
	e, _, _, _ := testServer(t)
	s := &Server{Engine: e, failures: map[string]attempts{}}
	check := func(host, peer, origin string) bool {
		request := httptest.NewRequest("POST", "http://"+host+"/api/v1/jobs", nil)
		request.RemoteAddr = peer
		request.Header.Set("Origin", origin)
		return s.sameOrigin(request)
	}
	const lan, local = "192.168.1.50:40000", "127.0.0.1:40000"

	// No public address: the Origin must match the Host that was used.
	if !check("localhost:17331", local, "http://localhost:17331") {
		t.Errorf("a local page was refused on this machine")
	}
	if check("localhost:17331", local, "http://evil.example") {
		t.Errorf("a foreign origin was accepted on this machine")
	}

	e.Options.PublicURL = "https://filebridge.example"
	if !check("filebridge.example", lan, "https://filebridge.example") {
		t.Errorf("the public origin was refused through the proxy")
	}
	if !check("localhost:17331", local, "http://localhost:17331") {
		t.Errorf("a local page was refused on this machine with a public address configured")
	}
	// A LAN client naming localhost does not get the local rule: only the public origin counts.
	if check("localhost:17331", lan, "http://localhost:17331") {
		t.Errorf("a LAN client naming localhost was given the local origin rule")
	}
	if check("filebridge.example", lan, "http://localhost:17331") {
		t.Errorf("a localhost origin was accepted through the proxy")
	}
	if check("filebridge.example", lan, "http://filebridge.example") {
		t.Errorf("the public origin over plain http was accepted")
	}
}

func agentSession(t *testing.T, ctx context.Context, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	transport := &tokenTransport{}
	transport.token.Store(token)
	client := mcp.NewClient(&mcp.Implementation{Name: "FileBridge test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: transport}, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func TestMCPToolHintsTellClientsWhatChangesThings(t *testing.T) {
	e, owner, server, _ := testServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	job, err := e.SaveJob(ctx, owner, "", 0, jobDraft("One", true))
	if err != nil {
		t.Fatal(err)
	}
	credential, err := e.CreateCredential(ctx, owner, engine.CredentialDraft{Name: "Hints", Scopes: []string{"jobs:read", "jobs:propose", "jobs:run", "proposals:read", "runs:read", "accounts:read"}, JobIDs: []string{job.ID}})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := agentSession(t, ctx, server.URL+"/mcp", credential.Token).ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	// Tools that start, change or stop a transfer must be marked destructive and not read-only.
	destructive := map[string]bool{"run_job": true, "apply_job_update": true, "cancel_run": true}
	readOnly := map[string]bool{"list_jobs": true, "get_job": true, "list_pending_proposals": true, "get_preview_actions": true, "get_run_status": true, "list_runs": true, "list_accounts": true}
	seen := map[string]bool{}
	for _, tool := range listed.Tools {
		seen[tool.Name] = true
		if tool.Annotations == nil || tool.Annotations.DestructiveHint == nil {
			t.Errorf("%s: missing hints", tool.Name)
			continue
		}
		if *tool.Annotations.DestructiveHint != destructive[tool.Name] {
			t.Errorf("%s: destructive hint is %v", tool.Name, *tool.Annotations.DestructiveHint)
		}
		if tool.Annotations.ReadOnlyHint != readOnly[tool.Name] {
			t.Errorf("%s: read-only hint is %v", tool.Name, tool.Annotations.ReadOnlyHint)
		}
	}
	for name := range destructive {
		if !seen[name] {
			t.Errorf("%s is not offered to a credential with jobs:run", name)
		}
	}
}

// leakySource fails the way a careless HTTP client would: with the address in the error.
type leakySource struct{ message string }

func (s leakySource) Metadata(context.Context, string, string) (drive.File, error) {
	return drive.File{}, errors.New(s.message)
}
func (s leakySource) Children(context.Context, string, string) ([]drive.File, error) {
	return nil, errors.New(s.message)
}
func (leakySource) Open(context.Context, drive.File) (io.ReadCloser, error) {
	panic("a failed listing never downloads")
}

func TestSourceErrorsNeverCarryTheSourceToAnAgent(t *testing.T) {
	const folder, resourceKey, saved = "PrivateFolderMarker7Qx", "0-ResourceKeyMarker9Zt", "example123"
	e, owner, server, _ := testServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	override := "https://drive.google.com/drive/folders/" + folder + "?resourcekey=" + resourceKey
	e.Options.DriveSource = leakySource{message: "Get \"https://www.googleapis.com/drive/v3/files/" + folder + "?resourceKey=" + resourceKey + "\": 404 for " + override}
	job, err := e.SaveJob(ctx, owner, "", 0, jobDraft("One", true))
	if err != nil {
		t.Fatal(err)
	}
	credential, err := e.CreateCredential(ctx, owner, engine.CredentialDraft{Name: "Agent", Scopes: []string{"jobs:read", "jobs:propose", "jobs:run", "proposals:read"}, JobIDs: []string{job.ID}})
	if err != nil {
		t.Fatal(err)
	}
	session := agentSession(t, ctx, server.URL+"/mcp", credential.Token)
	clean := func(where, text string) {
		t.Helper()
		for _, private := range []string{folder, resourceKey, saved, "googleapis.com"} {
			if strings.Contains(text, private) {
				t.Errorf("%s exposed %q: %s", where, private, text)
			}
		}
	}

	// Each of these fails for a different reason; none may echo the source back.
	requests := []map[string]any{
		{"jobId": job.ID, "expectedRevision": 1, "requestId": "redaction-override-01", "sourceUrl": override},
		{"jobId": job.ID, "expectedRevision": 1, "requestId": "redaction-configured-01"},
		{"jobId": job.ID, "expectedRevision": 1, "requestId": "redaction-wrong-host-01", "sourceUrl": "https://evil.example/drive/folders/" + folder + "?resourcekey=" + resourceKey},
		{"jobId": job.ID, "expectedRevision": 1, "requestId": "redaction-not-a-url-01", "sourceUrl": folder + " " + resourceKey},
		{"jobId": job.ID, "expectedRevision": 7, "requestId": "redaction-stale-01", "sourceUrl": override},
	}
	for _, arguments := range requests {
		name := arguments["requestId"].(string)
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "preview_job_update", Arguments: arguments})
		if err != nil {
			clean("MCP protocol error for "+name, err.Error())
			continue
		}
		if !result.IsError {
			t.Errorf("%s: a failing source produced a preview", name)
		}
		data, _ := json.Marshal(result)
		clean("MCP tool error for "+name, string(data))

		body := map[string]any{"expectedRevision": arguments["expectedRevision"], "requestId": name + "-rest"}
		if value, ok := arguments["sourceUrl"]; ok {
			body["sourceUrl"] = value
		}
		status, text, _ := call(t, server, credential.Token, "POST", "/api/v1/jobs/"+job.ID+"/preview", body, "")
		if status < 400 {
			t.Errorf("%s: REST preview succeeded with a failing source (%d)", name, status)
		}
		clean("REST error for "+name, string(text))
	}
	// run_job previews the configured source and fails the same way.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "run_job", Arguments: map[string]any{"jobId": job.ID, "expectedRevision": 1, "requestId": "redaction-run-01"}})
	if err == nil {
		data, _ := json.Marshal(result)
		clean("MCP run_job error", string(data))
	} else {
		clean("MCP run_job protocol error", err.Error())
	}
}
