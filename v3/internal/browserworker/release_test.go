package browserworker

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestReleaseItemUsesFixedPrivateRouteAndJSONIdentity(t *testing.T) {
	confirmed := hold(true)
	calls := 0
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body map[string]string
		if r.Method != "POST" || r.URL.Path != "/v1/tasks/"+testTask+"/release" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+testToken || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["itemId"] != "/projects/a%2Fb" {
			t.Error("release escaped fixed route/body")
		}
		if confirmed.get() {
			reply(w, 200, `{"ok":true}`)
		} else {
			reply(w, 200, `{"ok":false}`)
		}
	}), nil)
	if err := client.ReleaseItem(context.Background(), testTask, "/projects/a%2Fb"); err != nil {
		t.Fatal(err)
	}
	confirmed.set(false)
	wantKind(t, client.ReleaseItem(context.Background(), testTask, "/projects/a%2Fb"), KindProtocol)
	before := calls
	for _, invalid := range []string{"", "other", "/a\n", "/a\u0085", "/" + strings.Repeat("x", 2048)} {
		wantKind(t, client.ReleaseItem(context.Background(), testTask, invalid), KindRequest)
	}
	wantKind(t, client.ReleaseItem(context.Background(), "../tasks", "/item"), KindRequest)
	if calls != before {
		t.Fatal("invalid release identity reached worker")
	}
}
