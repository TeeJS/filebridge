package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func TestSeenHTTPBoundaryAndMetadataOnlyOwnerResponse(t *testing.T) {
	e, server, token, _, jobID := setupLoginAPI(t)
	ctx := context.Background()
	owner, _ := e.Auth.Authenticate(ctx, "Bearer "+token)
	endpoint := "/api/v1/jobs/" + jobID + "/seen"
	status, data, _ := call(t, server, token, "GET", endpoint, nil, "")
	var page model.WebSeenPage
	if err := json.Unmarshal(data, &page); err != nil || status != 200 || page.Items == nil || page.Scope == "" || page.JobRevision != 1 {
		t.Fatal("empty current context response", string(data), err)
	}
	id := model.RequestKey(page.Scope, "/projects/fetched")
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := store.Encode("web_seen", id, map[string]any{"ItemID": "/projects/fetched", "IssuePeriod": "2026-12", "RunID": "past-run", "CompletedAt": time.Now().UTC(), "RuleHash": "private-rule-hash", "Files": []model.FileOutcome{{RelativePath: "private-path-must-not-leak"}}})
		if err != nil {
			return err
		}
		row.JobID, row.State = page.Scope, "complete"
		_, err = tx.Put(ctx, row, 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	status, data, _ = call(t, server, token, "GET", endpoint, nil, "")
	if err = json.Unmarshal(data, &page); err != nil || status != 200 || len(page.Items) != 1 || strings.Contains(string(data), "private-path") || strings.Contains(string(data), "private-rule-hash") {
		t.Fatal("owner response leaked unrequested file metadata", string(data), err)
	}
	credential, err := e.CreateCredential(ctx, owner, engine.CredentialDraft{Name: "Scoped seen reader", Scopes: []string{"jobs:read", "runs:read"}, JobIDs: []string{jobID}})
	if err != nil {
		t.Fatal(err)
	}
	body := engine.ForgetWebSeenInput{ExpectedRevision: page.JobRevision, Scope: page.Scope, Entries: []engine.SeenEntryVersion{{ID: id, Version: 1}}, RequestID: "http-forget-selection", ConfirmForget: true}
	for _, value := range []struct {
		token  string
		method string
		path   string
		body   any
		want   int
	}{
		{"", "GET", endpoint, nil, 401},
		{credential.Token, "GET", endpoint, nil, 403},
		{credential.Token, "POST", endpoint + "/forget", body, 403},
		{token, "POST", endpoint + "/forget", map[string]any{"expectedRevision": 1, "scope": page.Scope, "entries": body.Entries, "requestId": body.RequestID}, 400},
		{token, "POST", endpoint + "/forget", map[string]any{"expectedRevision": 1, "scope": page.Scope, "entries": body.Entries, "requestId": body.RequestID, "confirmForget": true, "deleteFiles": true}, 400},
		{token, "POST", endpoint + "/forget", body, 200},
		{token, "POST", endpoint + "/forget", body, 200},
	} {
		status, data, _ = call(t, server, value.token, value.method, value.path, value.body, "")
		if status != value.want {
			t.Fatalf("seen HTTP %s: %d want %d: %s", value.method, status, value.want, data)
		}
	}
	status, data, _ = call(t, server, token, "GET", endpoint, nil, "")
	if err = json.Unmarshal(data, &page); err != nil || status != 200 || page.Total != 0 || page.Items == nil {
		t.Fatal("retired item stayed active", string(data), err)
	}
	row, _ := e.State.Get(ctx, "web_seen", id)
	if row.State != "forgotten" || row.Version != 2 {
		t.Fatal("forget discarded the entry incarnation", row)
	}
}
