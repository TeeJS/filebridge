package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

func TestRecoveryReviewHTTPIsOwnerOnlyVersionedAndRequiresConfirmation(t *testing.T) {
	e, owner, server, token := testServer(t)
	ctx := context.Background()
	intent := transfer.Intent{ID: model.ID(), RunID: "past-run", RootID: "pilot", RelativePath: "models/model.stl", State: "needs_review", Fault: "fixture preserved conflict"}
	if err := e.State.Put(ctx, intent); err != nil {
		t.Fatal(err)
	}
	status, data, _ := call(t, server, token, "GET", "/api/v1/inbox", nil, "")
	var inbox model.Inbox
	if err := json.Unmarshal(data, &inbox); err != nil || status != 200 || len(inbox.Recoveries) != 1 || len(inbox.Recoveries[0].ArtifactPaths) != 4 || inbox.Recoveries[0].Version != 1 {
		t.Fatalf("owner recovery detail missing: %s %v", data, err)
	}
	credential, err := e.CreateCredential(ctx, owner, engine.CredentialDraft{Name: "Scoped reader", Scopes: []string{"runs:read"}, AllJobs: true})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "/api/v1/recoveries/" + intent.ID + "/reviewed"
	body := map[string]any{"expectedVersion": 1, "confirmReviewed": true}
	for _, value := range []struct {
		token  string
		body   any
		status int
	}{
		{"", body, 401},
		{credential.Token, body, 403},
		{token, map[string]any{"expectedVersion": 1}, 400},
		{token, map[string]any{"expectedVersion": 2, "confirmReviewed": true}, 409},
		{token, map[string]any{"expectedVersion": 1, "confirmReviewed": true, "deleteFiles": true}, 400},
		{token, body, 200},
		{token, body, 200},
	} {
		status, data, _ = call(t, server, value.token, "POST", endpoint, value.body, "")
		if status != value.status {
			t.Fatalf("review HTTP status %d, want %d: %s", status, value.status, data)
		}
	}
	status, data, _ = call(t, server, token, "GET", "/api/v1/inbox", nil, "")
	if err = json.Unmarshal(data, &inbox); err != nil || status != 200 || len(inbox.Recoveries) != 0 {
		t.Fatal("reviewed attention did not clear", string(data), err)
	}
}
