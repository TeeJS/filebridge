package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type tokenTransport struct{ token atomic.Value }

func (t *tokenTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	copy := request.Clone(request.Context())
	copy.Header = request.Header.Clone()
	copy.Header.Set("Authorization", "Bearer "+t.token.Load().(string))
	return http.DefaultTransport.RoundTrip(copy)
}

type emptySource struct{}

func (emptySource) Metadata(context.Context, string, string) (drive.File, error) {
	return drive.File{ID: "root", Name: "Root", MIME: drive.FolderMIME}, nil
}
func (emptySource) Children(context.Context, string, string) ([]drive.File, error) {
	return []drive.File{}, nil
}
func (emptySource) Open(context.Context, drive.File) (io.ReadCloser, error) {
	panic("empty source never downloads")
}

func TestMCPUsesScopedAuthorityAndCannotSelfApprove(t *testing.T) {
	e, owner, server, management := testServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e.Options.DriveSource = emptySource{}
	one, err := e.SaveJob(ctx, owner, "", 0, jobDraft("One", true))
	if err != nil {
		t.Fatal(err)
	}
	two, err := e.SaveJob(ctx, owner, "", 0, jobDraft("Two", true))
	if err != nil {
		t.Fatal(err)
	}
	credential, err := e.CreateCredential(ctx, owner, engine.CredentialDraft{Name: "MCP agent", Scopes: []string{"jobs:read", "jobs:propose", "jobs:run", "proposals:read", "runs:read"}, JobIDs: []string{one.ID}})
	if err != nil {
		t.Fatal(err)
	}
	transport := &tokenTransport{}
	transport.token.Store(credential.Token)
	client := mcp.NewClient(&mcp.Implementation{Name: "FileBridge test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: &http.Client{Transport: transport}, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) < 7 {
		t.Fatal("expected agent tools are missing")
	}
	// An agent learns how to use FileBridge from the connection itself.
	if told := session.InitializeResult().Instructions; !strings.Contains(told, "run_job") || !strings.Contains(told, "how_to_use") || len(told) > 2000 {
		t.Fatalf("instructions of %d characters: %s", len(told), told)
	}
	guide, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "how_to_use", Arguments: map[string]any{}})
	if err != nil || guide.IsError {
		t.Fatalf("guide: %+v %v", guide, err)
	}
	// This token has every scope the guide speaks about, so each tool it names must exist.
	text, _ := json.Marshal(guide.StructuredContent)
	for _, name := range []string{"list_jobs", "get_job", "run_job", "preview_job_update", "apply_job_update", "get_run_status", "cancel_run"} {
		if !strings.Contains(string(text), name) || !slices.ContainsFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == name }) {
			t.Errorf("%s is missing from the guide or the tools", name)
		}
	}
	for _, tool := range listed.Tools {
		if strings.Contains(tool.Name, "approve") || strings.Contains(tool.Name, "credential") || strings.Contains(tool.Name, "config") {
			t.Fatalf("privileged tool exposed: %s", tool.Name)
		}
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_jobs", Arguments: map[string]any{}})
	if err != nil || result.IsError {
		t.Fatalf("list jobs: %+v %v", result, err)
	}
	data, _ := json.Marshal(result.StructuredContent)
	var jobs model.Page[model.Job]
	if err = json.Unmarshal(data, &jobs); err != nil || len(jobs.Items) != 1 || jobs.Items[0].ID != one.ID || strings.Contains(string(data), "example123") {
		t.Fatalf("MCP job scope/redaction failed: %s %v", data, err)
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "get_job", Arguments: map[string]any{"jobId": two.ID}})
	if err != nil || !result.IsError {
		t.Fatal("MCP read another job")
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "preview_job_update", Arguments: map[string]any{"jobId": one.ID, "expectedRevision": 1, "requestId": "mcp-preview-stable-01"}})
	if err != nil || result.IsError {
		t.Fatalf("MCP preview: %+v %v", result, err)
	}
	data, _ = json.Marshal(result.StructuredContent)
	var proposal model.Proposal
	if err = json.Unmarshal(data, &proposal); err != nil || proposal.ID == "" {
		t.Fatal("missing proposal")
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "apply_job_update", Arguments: map[string]any{"id": proposal.ID}})
	if err != nil || !result.IsError {
		t.Fatal("agent self-approved through MCP")
	}
	if _, err = e.DecideProposal(ctx, owner, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "apply_job_update", Arguments: map[string]any{"id": proposal.ID}})
	if err != nil || result.IsError {
		t.Fatalf("approved MCP apply: %+v %v", result, err)
	}
	data, _ = json.Marshal(result.StructuredContent)
	var run model.Run
	json.Unmarshal(data, &run)
	if run.ID == "" || run.JobID != one.ID || run.State != "queued" {
		t.Fatalf("bad queued result: %s", data)
	}
	reader, err := e.CreateCredential(ctx, owner, engine.CredentialDraft{Name: "Reader", Scopes: []string{"jobs:read"}, JobIDs: []string{one.ID}})
	if err != nil {
		t.Fatal(err)
	}
	transport.token.Store(reader.Token)
	if result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "run_job", Arguments: map[string]any{"jobId": one.ID, "expectedRevision": 1, "requestId": "reader-cannot-run"}}); err == nil && !result.IsError {
		t.Fatal("stateless request reused another credential's authority")
	}
	if err = e.RevokeCredential(ctx, owner, reader.Credential.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "list_jobs", Arguments: map[string]any{}}); err == nil {
		t.Fatal("revoked credential retained an MCP session")
	}
	status, _, _ := call(t, server, management, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}, "")
	if status != 403 {
		t.Fatal("management token was accepted as agent authority")
	}
}
