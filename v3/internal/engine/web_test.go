package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

type webFixtureFile struct{ name, data string }
type webFixture struct {
	mu                                      sync.Mutex
	spool, token                            string
	files                                   []webFixtureFile
	items                                   []browserworker.Event
	collections                             []browserworker.Event
	midway                                  func() // called while the first file comes in
	stops                                   string // why every task ends before its first item
	tasks                                   []browserworker.Task
	spoolMaxBytes                           int64
	corrupt, failedItem, truncated, changed, siteNoFile bool
	releases                                []string
	releaseFailure                          bool
	seenAtRelease                           func() bool
	releasedBeforeSeen                      bool
}

func (f *webFixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(401)
		return
	}
	jsonReply := func(value any) { w.Header().Set("Content-Type", "application/json"); json.NewEncoder(w).Encode(value) }
	switch {
	case r.Method == "GET" && r.URL.Path == "/v1/health":
		jsonReply(browserworker.Health{Status: "ok", Protocol: 1, BrowserAvailable: true, SpoolMaxBytes: f.spoolMaxBytes})
		return
	case r.Method == "POST" && r.URL.Path == "/v1/rules/validate":
		jsonReply(browserworker.RuleValidation{Valid: true, Issues: []browserworker.Issue{}})
		return
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/release"):
		var input struct {
			ItemID string `json:"itemId"`
		}
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			w.WriteHeader(400)
			return
		}
		f.releases = append(f.releases, input.ItemID)
		if f.seenAtRelease != nil && !f.seenAtRelease() {
			f.releasedBeforeSeen = true
		}
		if f.releaseFailure {
			w.WriteHeader(503)
			return
		}
		jsonReply(map[string]bool{"ok": true})
		return
	case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/v1/tasks/"):
		id := strings.TrimPrefix(r.URL.Path, "/v1/tasks/")
		if len(id) != 32 || strings.ContainsAny(id, "/\\.") {
			w.WriteHeader(400)
			return
		}
		root, err := os.OpenRoot(f.spool)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		defer root.Close()
		root.RemoveAll(id)
		jsonReply(map[string]bool{"ok": true})
		return
	case r.Method == "POST" && r.URL.Path == "/v1/tasks":
		var task browserworker.Task
		if json.NewDecoder(r.Body).Decode(&task) != nil {
			w.WriteHeader(400)
			return
		}
		f.tasks = append(f.tasks, task)
		w.Header().Set("Content-Type", "application/x-ndjson")
		emit := func(event browserworker.Event) { event.TaskID = task.TaskID; json.NewEncoder(w).Encode(event) }
		emit(browserworker.Event{Type: browserworker.EventPhase, Phase: "listing"})
		if f.stops != "" {
			emit(browserworker.Event{Type: browserworker.EventEnd, Stopped: true, ErrorKind: "fatal", Error: f.stops})
			return
		}
		if task.MaxCollections > 0 {
			for _, event := range f.collections {
				event.Type = browserworker.EventCollection
				emit(event)
			}
		}
		wanted := func(id string) bool {
			if task.ItemIDs != nil {
				for _, item := range task.ItemIDs {
					if item == id {
						return true
					}
				}
				return false
			}
			for _, seen := range task.SeenItemIDs {
				if seen == id {
					return false
				}
			}
			return true
		}
		count := 0
		for _, original := range f.items {
			if !wanted(original.ItemID) || count >= task.MaxItems {
				continue
			}
			count++
			event := original
			if task.Kind == browserworker.KindPreview {
				event.Type = browserworker.EventItem
				emit(event)
				continue
			}
			event.Type = browserworker.EventItemStart
			if f.changed {
				event.Name = "Changed after preview"
			}
			emit(event)
			if err := os.Mkdir(filepath.Join(f.spool, task.TaskID), 0700); err != nil && !os.IsExist(err) {
				w.WriteHeader(500)
				return
			}
			if f.midway != nil {
				emit(browserworker.Event{Type: browserworker.EventProgress, ItemID: event.ItemID, Filename: "model.stl", Bytes: 12 << 20, File: 1, FileCount: 2})
				w.(http.Flusher).Flush()
				f.midway()
			}
			names := []string{}
			for i, file := range f.files {
				digest := sha256.Sum256([]byte(file.data))
				data := file.data
				if f.corrupt && i == len(f.files)-1 {
					data = "corrupt"
				}
				fileID := fmt.Sprintf("i%04d-f%03d", count, i+1)
				if os.WriteFile(filepath.Join(f.spool, task.TaskID, fileID), []byte(data), 0600) != nil {
					return
				}
				emit(browserworker.Event{Type: browserworker.EventFileStaged, ItemID: event.ItemID, Filename: file.name, RelativeStagedPath: task.TaskID + "/" + fileID, Bytes: int64(len(file.data)), SHA256: hex.EncodeToString(digest[:]), FinalURLHost: "files.example.test"})
				names = append(names, file.name)
				if f.truncated {
					return
				}
			}
			done := browserworker.Event{Type: browserworker.EventItemDone, ItemID: event.ItemID, OK: !f.failedItem && !f.siteNoFile, Files: names}
			if f.siteNoFile {
				done.ErrorKind = "site-no-file"
				done.Error = "The site says this item has no file: \"File not found.\"."
			}
			if f.failedItem {
				done.ErrorKind = "download-failed"
				done.Error = "Fixture item incomplete"
			}
			emit(done)
		}
		emit(browserworker.Event{Type: browserworker.EventEnd, OK: true})
		return
	default:
		w.WriteHeader(404)
	}
}
func setupWeb(t *testing.T) (*Engine, auth.Principal, model.Job, *webFixture, browserworker.Rule) {
	t.Helper()
	e, owner := testEngine(t)
	f := &webFixture{spool: t.TempDir(), token: strings.Repeat("w", 64), files: []webFixtureFile{{"model.stl", "verified model"}, {"license.txt", "license"}}, items: []browserworker.Event{{ItemID: "/projects/model", Name: "Model", RelativeFolder: "Site/2026-12/Model", IssueDate: "2026-12-01"}}}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	client, err := browserworker.New(browserworker.Options{BaseURL: server.URL, Token: f.token, SpoolDir: f.spool})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	e.Options.Worker, e.Options.WorkerSpool = client, f.spool
	rule := browserworker.Rule{Protocol: 1, ID: "fixture-site", Name: "Site", Hosts: []string{"site.example.test"}, DownloadHosts: []string{"files.example.test"}, Auth: browserworker.RuleAuth{LoginURL: "https://site.example.test/login", SignedInSelector: ".signed-in", LoggedOutURLIncludes: []string{"/login"}, Hosts: []string{}}, Listing: browserworker.RuleListing{ItemSelector: "a.item"}, Item: browserworker.RuleItem{NameSelector: "h1", DateSelector: "time", Prepare: []browserworker.Locator{}, Download: browserworker.Locator{By: "css", Selector: "a.download"}}, PathPattern: "{site}/{yyyy}-{mm}/{item}"}
	definition, _ := json.Marshal(rule)
	if _, err = e.SaveRule(context.Background(), owner, rule.ID, definition); err != nil {
		t.Fatal(err)
	}
	draft := draftJob()
	draft.Provider = "web"
	draft.SourceURL = "https://site.example.test/projects"
	draft.RelativeDestination = "models"
	draft.Authority = "autonomous"
	draft.AllowedHosts = []string{"site.example.test", "files.example.test"}
	draft.Web = &model.WebOptions{RuleID: rule.ID, MaxItems: new(4)}
	job, err := e.SaveJob(context.Background(), owner, "", 0, draft)
	if err != nil {
		t.Fatal(err)
	}
	return e, owner, job, f, rule
}
func webPreview(t *testing.T, e *Engine, p auth.Principal, job model.Job, id string) model.Proposal {
	t.Helper()
	proposal, err := e.Preview(context.Background(), p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: id})
	if err != nil {
		t.Fatal(err)
	}
	return proposal
}
func webRun(t *testing.T, e *Engine, p auth.Principal, proposal model.Proposal) model.RunDetail {
	t.Helper()
	run, err := e.ApplyProposal(context.Background(), p, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.execute(context.Background(), run.ID)
	result, err := e.GetRun(context.Background(), p, run.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func TestWebPreviewUnknownTotalsExactItemsAndSeenAfterComplete(t *testing.T) {
	e, p, job, f, _ := setupWeb(t)
	proposal := webPreview(t, e, p, job, "web-preview-first")
	if proposal.Preview.Counts.Files != nil || proposal.Preview.Counts.Bytes != nil || len(proposal.Preview.Actions.Items) != 1 {
		t.Fatalf("unknown totals fabricated: %+v", proposal.Preview)
	}
	if _, err := os.Stat(filepath.Join(e.Options.Roots[0].Path, "models")); !os.IsNotExist(err) {
		t.Fatal("preview wrote destination")
	}
	result := webRun(t, e, p, proposal)
	if result.State != "succeeded" || result.Files != 2 {
		t.Fatalf("run: %+v", result)
	}
	for _, file := range f.files {
		data, err := os.ReadFile(filepath.Join(e.Options.Roots[0].Path, "models/Site/2026-12/Model", file.name))
		if err != nil || string(data) != file.data {
			t.Fatalf("file %s: %q %v", file.name, data, err)
		}
	}
	rows, err := e.State.Scan(context.Background(), store.Query{Kind: "web_seen", Limit: 10})
	if err != nil || rows.Total != 1 {
		t.Fatal("seen was not committed", err)
	}
	second := webPreview(t, e, p, job, "web-preview-second")
	if len(second.Preview.Actions.Items) != 0 || second.Preview.Counts.Files == nil || *second.Preview.Counts.Files != 0 {
		t.Fatal("seen item was offered again")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.tasks) != 3 || len(f.tasks[1].ItemIDs) != 1 || f.tasks[1].ItemIDs[0] != "/projects/model" || len(f.tasks[2].SeenItemIDs) != 1 {
		t.Fatalf("task authorization/seen: %+v", f.tasks)
	}
}
func TestWebFailedStagingAndChangedMetadataNeverPublishOrMarkSeen(t *testing.T) {
	for _, mode := range []string{"corrupt", "item-failed", "truncated", "changed"} {
		t.Run(mode, func(t *testing.T) {
			e, p, job, f, _ := setupWeb(t)
			proposal := webPreview(t, e, p, job, "web-reject-"+mode)
			f.mu.Lock()
			f.corrupt = mode == "corrupt"
			f.failedItem = mode == "item-failed"
			f.truncated = mode == "truncated"
			f.changed = mode == "changed"
			f.mu.Unlock()
			result := webRun(t, e, p, proposal)
			if result.State != "failed" {
				t.Fatalf("bad task succeeded: %+v", result)
			}
			if mode == "item-failed" && (len(result.Outcomes.Items) != 1 || !strings.Contains(result.Outcomes.Items[0].Message, "Fixture item incomplete")) {
				t.Fatalf("the run does not give the worker's reason: %+v", result.Outcomes.Items)
			}
			rows, _ := e.State.Scan(context.Background(), store.Query{Kind: "web_seen", Limit: 10})
			if rows.Total != 0 {
				t.Fatal("incomplete item marked seen")
			}
			if len(f.releases) != 0 {
				t.Fatal("failed or unseen item was released")
			}
			if _, err := os.Stat(filepath.Join(e.Options.Roots[0].Path, "models")); !os.IsNotExist(err) {
				t.Fatal("item published before all staging was verified")
			}
		})
	}
}

func TestWebItemTheSiteHasNoFileForIsSkippedNotFailed(t *testing.T) {
	e, p, job, f, _ := setupWeb(t)
	proposal := webPreview(t, e, p, job, "web-site-no-file")
	f.mu.Lock()
	f.files, f.siteNoFile = nil, true
	f.mu.Unlock()
	result := webRun(t, e, p, proposal)
	if result.State != "succeeded" || len(result.Outcomes.Items) != 1 {
		t.Fatalf("an item the site has no file for failed the run: %+v", result)
	}
	item := result.Outcomes.Items[0]
	if item.State != "skipped" || !strings.Contains(item.Message, "has no file") || !strings.Contains(item.Message, "next run looks again") {
		t.Fatalf("the outcome does not say why it was skipped: %+v", item)
	}
	rows, _ := e.State.Scan(context.Background(), store.Query{Kind: "web_seen", Limit: 10})
	if rows.Total != 0 {
		t.Fatal("an item with no file was marked seen")
	}
}

func TestWebReleaseOnlyAfterSeenAndReleaseFailureIsWarning(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprint(refused), func(t *testing.T) {
			e, p, job, f, _ := setupWeb(t)
			f.releaseFailure = refused
			f.seenAtRelease = func() bool {
				rows, err := e.State.Scan(context.Background(), store.Query{Kind: "web_seen", Limit: 10})
				return err == nil && rows.Total == 1
			}
			result := webRun(t, e, p, webPreview(t, e, p, job, "web-release-confirmed"))
			f.mu.Lock()
			defer f.mu.Unlock()
			if result.State != "succeeded" || len(f.releases) != 1 || f.releases[0] != "/projects/model" || f.releasedBeforeSeen {
				t.Fatalf("unsafe release or changed success: %+v %+v", result, f.releases)
			}
			cleanupWarning := false
			for _, warning := range result.Warnings {
				cleanupWarning = cleanupWarning || strings.Contains(warning, "temporary download spool")
			}
			if cleanupWarning != refused {
				t.Fatal("release warning did not match cleanup failure")
			}
		})
	}
}
func TestWebExistingConflictPreservedAndVerifiedPartialRetry(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(fmt.Sprint(same), func(t *testing.T) {
			e, p, job, f, _ := setupWeb(t)
			folder := filepath.Join(e.Options.Roots[0].Path, "models/Site/2026-12/Model")
			if err := os.MkdirAll(folder, 0755); err != nil {
				t.Fatal(err)
			}
			data := "owner bytes"
			if same {
				data = f.files[0].data
			}
			first := filepath.Join(folder, "model.stl")
			if err := os.WriteFile(first, []byte(data), 0644); err != nil {
				t.Fatal(err)
			}
			old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
			if err := os.Chtimes(first, old, old); err != nil {
				t.Fatal(err)
			}
			result := webRun(t, e, p, webPreview(t, e, p, job, "web-existing-retry"))
			got, _ := os.ReadFile(first)
			info, _ := os.Stat(first)
			if string(got) != data || !info.ModTime().Equal(old) {
				t.Fatal("existing file was replaced")
			}
			rows, _ := e.State.Scan(context.Background(), store.Query{Kind: "web_seen", Limit: 10})
			if same {
				if result.State != "succeeded" || rows.Total != 1 {
					t.Fatalf("safe partial retry failed: %+v", result)
				}
			} else {
				if result.State != "failed" || rows.Total != 0 {
					t.Fatal("conflicting item succeeded")
				}
				if _, err := os.Stat(filepath.Join(folder, "license.txt")); !os.IsNotExist(err) {
					t.Fatal("other item file published before conflict preflight")
				}
			}
		})
	}
}
func TestWebRuleRevisionAndZeroMaxItems(t *testing.T) {
	e, p, job, f, rule := setupWeb(t)
	proposal := webPreview(t, e, p, job, "web-rule-revision")
	rule.Name = "Edited"
	data, _ := json.Marshal(rule)
	if _, err := e.SaveRule(context.Background(), p, rule.ID, data); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ApplyProposal(context.Background(), p, proposal.ID); err == nil {
		t.Fatal("changed rule authorized old plan")
	}
	draft := job.JobDraft
	draft.Web = &model.WebOptions{RuleID: rule.ID, MaxItems: new(0)}
	var err error
	job, err = e.SaveJob(context.Background(), p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	before := len(f.tasks)
	f.mu.Unlock()
	e.Options.Worker = nil // Explicit zero performs no provider operation.
	empty := webPreview(t, e, p, job, "web-zero-max-items")
	result := webRun(t, e, p, empty)
	f.mu.Lock()
	after := len(f.tasks)
	f.mu.Unlock()
	if after != before || result.State != "succeeded" || result.Files != 0 {
		t.Fatal("maxItems zero fetched items")
	}
}
func TestWebJobWithoutItemLimitOffersEveryNewItem(t *testing.T) {
	e, p, job, f, rule := setupWeb(t)
	f.items = nil
	for i := range 25 {
		name := fmt.Sprintf("Model %02d", i)
		f.items = append(f.items, browserworker.Event{ItemID: fmt.Sprintf("/projects/model-%02d", i), Name: name, RelativeFolder: "Site/2026-12/" + name, IssueDate: "2026-12-01"})
	}
	if limited := webPreview(t, e, p, job, "web-four-at-most"); limited.Preview.Actions.Total != 4 {
		t.Fatalf("a limit of 4 offered %d items", limited.Preview.Actions.Total)
	}
	draft := job.JobDraft
	draft.Web = &model.WebOptions{RuleID: rule.ID}
	job, err := e.SaveJob(context.Background(), p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	if job.Web.MaxItems != nil {
		t.Fatal("an empty limit was saved as a number")
	}
	if all := webPreview(t, e, p, job, "web-no-item-limit"); all.Preview.Actions.Total != 25 {
		t.Fatalf("no limit offered %d of 25 items", all.Preview.Actions.Total)
	}
}
func TestWindowsFolderSeparatorsAreAccepted(t *testing.T) {
	e, p, job, _, rule := setupWeb(t)
	ctx := context.Background()
	rule.PathPattern = `{site}\{yyyy}-{mm}\{item}`
	data, _ := json.Marshal(rule)
	if _, err := e.SaveRule(ctx, p, rule.ID, data); err != nil {
		t.Fatal(err)
	}
	saved, err := e.webRule(ctx, rule.ID)
	if err != nil || saved.Definition.PathPattern != "{site}/{yyyy}-{mm}/{item}" {
		t.Fatalf("rule pattern: %q %v", saved.Definition.PathPattern, err)
	}
	draft := job.JobDraft
	draft.RelativeDestination = `Z:\Stardom\3D Models\_downloads\`
	job, err = e.SaveJob(ctx, p, job.ID, job.Revision, draft)
	if err != nil || job.RelativeDestination != "Stardom/3D Models/_downloads" {
		t.Fatalf("job folder: %q %v", job.RelativeDestination, err)
	}
	draft.RelativeDestination = `\\megaplex\homedirs\Stardom`
	if _, err = e.SaveJob(ctx, p, job.ID, job.Revision, draft); err == nil {
		t.Fatal("a network path became a folder named after the server")
	}
}
func TestWebRuleScopedCredentialCannotEditAndFiltersRetainOldLedger(t *testing.T) {
	e, p, job, f, rule := setupWeb(t)
	agent, _ := testAgent(t, e, job.ID, "Agent")
	data, _ := json.Marshal(rule)
	if _, err := e.SaveRule(context.Background(), agent, rule.ID, data); err == nil {
		t.Fatal("agent edited site rule")
	}
	draft := job.JobDraft
	draft.Include = []string{"*.stl"}
	var err error
	job, err = e.SaveJob(context.Background(), p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	if result := webRun(t, e, p, webPreview(t, e, p, job, "web-filter-stl")); result.State != "succeeded" || result.Files != 1 {
		t.Fatal("STL filter failed", result)
	}
	if _, err := os.Stat(filepath.Join(e.Options.Roots[0].Path, "models/Site/2026-12/Model/license.txt")); !os.IsNotExist(err) {
		t.Fatal("excluded file published")
	}
	draft = job.JobDraft
	draft.Include = []string{"*.txt"}
	job, err = e.SaveJob(context.Background(), p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	if result := webRun(t, e, p, webPreview(t, e, p, job, "web-filter-txt")); result.State != "succeeded" || result.Files != 1 {
		t.Fatal("changed filter failed", result)
	}
	rows, _ := e.State.Scan(context.Background(), store.Query{Kind: "web_seen", Limit: 10})
	if rows.Total != 2 {
		t.Fatal("filter change erased prior ledger")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.tasks[2].SeenItemIDs) != 0 {
		t.Fatal("new filter silently reused old completion context")
	}
}

func TestWebPortableItemFolderConflictsExcludeEveryMember(t *testing.T) {
	for _, parentAlias := range []bool{false, true} {
		t.Run(fmt.Sprint(parentAlias), func(t *testing.T) {
			e, p, job, f, rule := setupWeb(t)
			f.mu.Lock()
			if parentAlias {
				f.items = []browserworker.Event{{ItemID: "/projects/one", Name: "One", Collection: "Set", RelativeFolder: "Site/Set/One", IssueDate: "2026-12-01"}, {ItemID: "/projects/two", Name: "Two", Collection: "set", RelativeFolder: "Site/set/Two", IssueDate: "2026-12-01"}}
			} else {
				f.items = append(f.items, browserworker.Event{ItemID: "/projects/two", Name: "model", RelativeFolder: "Site/2026-12/model", IssueDate: "2026-12-01"})
			}
			f.mu.Unlock()
			if parentAlias {
				rule.PathPattern = "{site}/{collection}/{item}"
				data, _ := json.Marshal(rule)
				if _, err := e.SaveRule(context.Background(), p, rule.ID, data); err != nil {
					t.Fatal(err)
				}
			}
			proposal := webPreview(t, e, p, job, "web-folder-conflicts")
			if len(proposal.Preview.Actions.Items) != 0 || len(proposal.Preview.Issues) != 2 {
				t.Fatalf("conflict members retained: %+v", proposal.Preview)
			}
			if result := webRun(t, e, p, proposal); result.State != "failed" || result.Files != 0 {
				t.Fatal("conflicted items executed", result)
			}
		})
	}
}

func TestWebIdenticalFileWithLegacyRecoveryIsPreservedAndUnseen(t *testing.T) {
	e, p, job, f, _ := setupWeb(t)
	folder := filepath.Join(e.Options.Roots[0].Path, "models/Site/2026-12/Model")
	if err := os.MkdirAll(folder, 0755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"model.stl": f.files[0].data, "model.stl.~fsync-old": "retained recovery"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	result := webRun(t, e, p, webPreview(t, e, p, job, "web-legacy-recovery"))
	if result.State != "failed" || result.Files != 0 {
		t.Fatal("legacy recovery was bypassed", result)
	}
	if _, err := os.Stat(filepath.Join(folder, "license.txt")); !os.IsNotExist(err) {
		t.Fatal("published beside unresolved recovery")
	}
	rows, _ := e.State.Scan(context.Background(), store.Query{Kind: "web_seen", Limit: 10})
	if rows.Total != 0 {
		t.Fatal("legacy item marked seen")
	}
}
func TestScopedRulesAndAccountsFollowJobRestrictions(t *testing.T) {
	e, owner, job, _, rule := setupWeb(t)
	rule.ID, rule.Name = "other-site", "Private other rule"
	data, _ := json.Marshal(rule)
	if _, err := e.SaveRule(context.Background(), owner, rule.ID, data); err != nil {
		t.Fatal(err)
	}
	_, token, err := e.Auth.Create(context.Background(), "Restricted", []string{"jobs:read", "accounts:read"}, []string{job.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.Auth.Authenticate(context.Background(), "Bearer "+token)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := e.Rules(context.Background(), p)
	if err != nil || len(rules) != 1 || rules[0].ID != job.Web.RuleID {
		t.Fatalf("rules leaked: %+v %v", rules, err)
	}
	accounts, err := e.Accounts(context.Background(), p)
	if err != nil || len(accounts) != 1 || accounts[0].ID != job.Web.RuleID {
		t.Fatalf("accounts leaked: %+v %v", accounts, err)
	}
}

func TestAgentWebPreviewCannotSteerSessionAndFailedAttemptsAreRateLimited(t *testing.T) {
	e, owner, job, f, _ := setupWeb(t)
	agent, _ := testAgent(t, e, job.ID, "Agent")
	badURL := "https://site.example.test/logout?consume=credit"
	if _, err := e.Preview(context.Background(), agent, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "web-agent-steer", SourceURL: &badURL}); err == nil {
		t.Fatal("agent steered signed-in browser")
	}
	f.mu.Lock()
	browsed := len(f.tasks)
	f.mu.Unlock()
	if browsed != 0 {
		t.Fatal("forbidden override visited source")
	}
	client := e.Options.Worker
	e.Options.Worker = nil
	if _, err := e.Preview(context.Background(), agent, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "web-agent-failed"}); err == nil {
		t.Fatal("missing worker succeeded")
	}
	e.Options.Worker = client
	if _, err := e.Preview(context.Background(), agent, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "web-agent-too-soon"}); !retryPreviewLater(err) {
		t.Fatal("failed attempt did not throttle agent", err)
	}
	webPreview(t, e, owner, job, "web-owner-can-retry")
}
func TestWebProviderBraceTextStaysLiteralAndBadItemIsExcluded(t *testing.T) {
	e, p, job, f, _ := setupWeb(t)
	f.mu.Lock()
	f.items = []browserworker.Event{{ItemID: "/projects/braces", Name: "Model {dd}", RelativeFolder: "Site/2026-12/Model {dd}", IssueDate: "2026-12-01"}, {ItemID: "/projects/bad", Name: "Bad", RelativeFolder: "safe-but-unexpected", IssueDate: "2026-12-01"}}
	f.mu.Unlock()
	proposal := webPreview(t, e, p, job, "web-braces-and-bad-item")
	if len(proposal.Preview.Actions.Items) != 1 || !strings.Contains(proposal.Preview.Actions.Items[0].RelativePath, "{dd}") || len(proposal.Preview.Issues) != 1 {
		t.Fatalf("literal/bad item handling: %+v", proposal.Preview)
	}
	result := webRun(t, e, p, proposal)
	if result.State != "failed" || result.Files != 2 {
		t.Fatalf("good item did not finish beside bad item: %+v", result)
	}
	rows, _ := e.State.Scan(context.Background(), store.Query{Kind: "web_seen", Limit: 10})
	if rows.Total != 1 {
		t.Fatal("good completion not retained")
	}
}
func TestWebQuotaBoundsDownloadAndAllFilteredItemHasOutcome(t *testing.T) {
	e, p, job, f, _ := setupWeb(t)
	f.mu.Lock()
	f.spoolMaxBytes = 1 << 30
	f.mu.Unlock()
	e.Options.WebMaxFileBytes = 1 << 40
	draft := job.JobDraft
	draft.Include = []string{"*.never"}
	var err error
	job, err = e.SaveJob(context.Background(), p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	result := webRun(t, e, p, webPreview(t, e, p, job, "web-quota-filtered"))
	if result.State != "succeeded" || result.Files != 0 || len(result.Outcomes.Items) != 1 || result.Outcomes.Items[0].State != "skipped" {
		t.Fatalf("filtered outcome missing: %+v", result)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, task := range f.tasks {
		if task.Limits.MaxFileBytes != 1<<30 {
			t.Fatal("task exceeded spool quota")
		}
	}
}
