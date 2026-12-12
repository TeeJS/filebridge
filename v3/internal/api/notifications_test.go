package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/engine"
)

func TestNotificationRouteOwnerAndBodyValidation(t *testing.T) {
	e, owner, server, token := testServer(t)
	created, err := e.CreateCredential(context.Background(), owner, engine.CredentialDraft{Name: "Notification reader", Scopes: []string{"jobs:read"}, AllJobs: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []struct {
		token, body string
		want        int
	}{
		{"", `{}`, http.StatusUnauthorized},
		{created.Token, `{}`, http.StatusForbidden},
		{token, `{"url":"https://example.com/not-a-target"}`, http.StatusBadRequest},
		{token, `{}`, http.StatusServiceUnavailable},
	} {
		status, body, _ := call(t, server, value.token, http.MethodPost, "/api/v1/notifications/test", value.body, "")
		if status != value.want || strings.Contains(string(body), "not-a-target") {
			t.Fatal(status, value.want, string(body))
		}
	}
	status, body, _ := call(t, server, token, http.MethodPatch, "/api/v1/config", `{"webhookUrl":"https://127.0.0.1/secret-token"}`, "")
	if status != http.StatusBadRequest || strings.Contains(string(body), "secret-token") || !strings.Contains(string(body), "public HTTPS") {
		t.Fatal("invalid URL saved or echoed", status, string(body))
	}
}
