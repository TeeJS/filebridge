package onedrive

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
)

func TestFolderID(t *testing.T) {
	share := func(link string) string { return "share|u!" + base64.RawURLEncoding.EncodeToString([]byte(link)) }
	short := "https://1drv.ms/f/c/abc123/EhExample_token-x?e=AbCdEf"
	long := "https://onedrive.live.com/?authkey=%21AbC&id=ABC123%21456&cid=ABC123"
	for link, want := range map[string]string{
		short:              share(short),
		" " + short + "\n": share(short),
		long:               share(long),
		"https://onedrive.live.com/?id=ABC123%21456&cid=ABC123":                                        "item|abc123|ABC123!456",
		"https://onedrive.live.com/?id=ABC123%21456":                                                   "item|abc123|ABC123!456",
		"https://onedrive.live.com/?id=%2Fpersonal%2Fabc123%2FDocuments%2F3D%20Models%2FDroids&view=0": "path|3D Models/Droids",
	} {
		if got, err := FolderID(link); err != nil || got != want {
			t.Errorf("%s -> %q %v, want %q", link, got, err, want)
		}
	}
	for _, link := range []string{"", "https://1drv.ms/", "http://1drv.ms/f/x", "https://onedrive.live.com/", "https://onedrive.live.com/?id=%2Fpersonal%2Fabc123%2FDocuments", "https://1drv.ms.evil.example/f/x", "https://drive.google.com/drive/folders/abc", "https://user@1drv.ms/f/x"} {
		if got, err := FolderID(link); err == nil {
			t.Errorf("accepted %q as %q", link, got)
		}
	}
}

// graph is a small stand-in for Microsoft Graph and its download servers.
type graph struct {
	*httptest.Server
	asked     []string
	throttled int
	expired   bool
	prefer    string
}

func newGraph(t *testing.T) (*graph, *Client) {
	t.Helper()
	g := &graph{}
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "J") }))
	t.Cleanup(files.Close)
	pages := map[string]string{
		"/shares/u!dG9rZW4/driveItem": `{"id":"TOP!1","name":"Shared models","folder":{"childCount":5},"parentReference":{"driveId":"theirs"}}`,
		"/drives/theirs/items/TOP!1/children": `{"value":[
			{"id":"F!1","name":"one.stl","size":1,"file":{"hashes":{"quickXorHash":"SgAAAAAAAAAAAAAAAQAAAAAAAAA="}},"fileSystemInfo":{"lastModifiedDateTime":"2026-12-01T10:00:00Z"},"lastModifiedDateTime":"2026-12-05T10:00:00Z"},
			{"id":"N!1","name":"Notes","package":{"type":"oneNote"}},
			{"id":"X!1","name":"gone.stl","deleted":{"state":"deleted"}}],
			"@odata.nextLink":"NEXT"}`,
		"/drives/theirs/items/TOP!1/children/more": `{"value":[
			{"id":"D!1","name":"sub","folder":{"childCount":1},"parentReference":{"driveId":"theirs"}},
			{"id":"L!1","name":"Added folder","remoteItem":{"id":"R!9","name":"Original name","folder":{"childCount":1},"parentReference":{"driveId":"third"}}}]}`,
		"/drives/theirs/items/D!1/children": `{"value":[{"id":"F!2","name":"two.stl","size":1,"file":{"hashes":{}},"parentReference":{"driveId":"theirs"}}]}`,
		"/drives/third/items/R!9/children":  `{"value":[{"id":"L!2","name":"Back","remoteItem":{"id":"TOP!1","name":"Shared models","folder":{},"parentReference":{"driveId":"theirs"}}}]}`,
	}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.asked = append(g.asked, r.Method+" "+r.URL.Path)
		if value := r.Header.Get("Prefer"); value != "" {
			g.prefer = value
		}
		if g.expired && r.Header.Get("Authorization") != "Bearer renewed" {
			w.WriteHeader(401)
			return
		}
		if g.throttled > 0 {
			g.throttled--
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/content") {
			http.Redirect(w, r, files.URL+"/download", http.StatusFound)
			return
		}
		body, ok := pages[r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, strings.Replace(body, "NEXT", g.URL+r.URL.Path+"/more", 1))
	}))
	t.Cleanup(g.Close)
	return g, &Client{HTTP: g.Client(), BaseURL: g.URL, Token: func(context.Context) (string, error) { return "token", nil }, Sleep: func(context.Context, time.Duration) error { return nil }}
}

func TestSharedFolderIsPlannedLikeDrive(t *testing.T) {
	g, client := newGraph(t)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	job := model.JobDraft{RelativeDestination: "models", Compare: model.Compare{Mode: "changed", Size: true, Time: true}}
	plan, err := drive.PlanDrive(context.Background(), client, root, job, "share|u!dG9rZW4", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]drive.File{}
	for _, copy := range plan.Copies {
		got[copy.RelativePath] = copy.File
	}
	one, two := got["models/one.stl"], got["models/sub/two.stl"]
	if len(got) != 2 || one.ID != "item|theirs|F!1" || one.QuickXor == "" || one.Size != "1" || !one.ModifiedAt().Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) || two.ID != "item|theirs|F!2" {
		t.Fatalf("plan: %+v", got)
	}
	if len(plan.Skips) != 1 || plan.Skips[0].Path != "Notes" {
		t.Fatalf("skips: %+v", plan.Skips)
	}
	// A folder that was added here and leads back to the start ends, with a note.
	if len(plan.Errors) != 1 || plan.Errors[0].Path != "Added folder/Back" || plan.Errors[0].Code != "loop" {
		t.Fatalf("errors: %+v", plan.Errors)
	}
	if g.prefer != "redeemSharingLinkIfNecessary" {
		t.Fatal("the sharing link was not opened for this account")
	}
	body, err := client.Open(context.Background(), one)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if data, _ := io.ReadAll(body); string(data) != "J" {
		t.Fatalf("download: %q", data)
	}
	for _, request := range g.asked {
		if !strings.HasPrefix(request, "GET ") {
			t.Fatal("something other than reading was asked:", request)
		}
	}
}

func TestWaitsAndRenewsTheSignIn(t *testing.T) {
	g, client := newGraph(t)
	waits := []time.Duration{}
	client.Sleep = func(_ context.Context, delay time.Duration) error { waits = append(waits, delay); return nil }
	g.throttled = 2
	if _, err := client.Metadata(context.Background(), "share|u!dG9rZW4", ""); err != nil || fmt.Sprint(waits) != "[7s 7s]" {
		t.Fatal("did not wait as asked", waits, err)
	}
	g.expired = true
	renewals := 0
	client.ForceToken = func(context.Context) (string, error) { renewals++; return "renewed", nil }
	client.Token = func(context.Context) (string, error) {
		if renewals > 0 {
			return "renewed", nil
		}
		return "token", nil
	}
	if _, err := client.Metadata(context.Background(), "share|u!dG9rZW4", ""); err != nil || renewals != 1 {
		t.Fatal("sign-in not renewed once", renewals, err)
	}
	var failure *drive.Error
	if _, err := client.Metadata(context.Background(), "item|theirs|missing", ""); !errors.As(err, &failure) || failure.Code != "not_found" {
		t.Fatal(err)
	}
	for _, id := range []string{"", "item|a", "item|a|b/c", "item|..|b", "path|../x", "share|u!a/b", "https://graph.microsoft.com"} {
		if _, err := client.Metadata(context.Background(), id, ""); err == nil {
			t.Errorf("asked for %q", id)
		}
	}
}

func TestNextPageStaysWithMicrosoft(t *testing.T) {
	asked := false
	stranger := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	defer stranger.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"value":[],"@odata.nextLink":%q}`, stranger.URL+"/next")
	}))
	defer server.Close()
	client := &Client{HTTP: server.Client(), BaseURL: server.URL, Token: func(context.Context) (string, error) { return "token", nil }}
	if _, err := client.Children(context.Background(), "item|a|b", ""); err == nil || asked {
		t.Fatal("the sign-in was sent to another server", err)
	}
}
