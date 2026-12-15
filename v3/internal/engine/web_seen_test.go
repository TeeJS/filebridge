package engine

import (
	"context"
	"errors"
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

func putSeenFixture(t *testing.T, e *Engine, scope, item string) SeenEntryVersion {
	t.Helper()
	id := model.RequestKey(scope, item)
	restoreFixtureRow(t, e.State, "web_seen", id, scope, "complete", webSeen{ItemID: item, IssuePeriod: "2026-12", RunID: "past-run", CompletedAt: time.Now().UTC()})
	return SeenEntryVersion{ID: id, Version: 1}
}

func TestForgetSeenInvalidatesPreviewsPreservesBytesAndOnlyReoffersOnFreshPreview(t *testing.T) {
	e, owner, job, fixture, _ := setupWeb(t)
	ctx := context.Background()
	completed := webRun(t, e, owner, webPreview(t, e, owner, job, "seen-first-download"))
	if completed.State != "succeeded" {
		t.Fatal(completed)
	}
	pending := webPreview(t, e, owner, job, "seen-pending-preview")
	approved := webPreview(t, e, owner, job, "seen-approved-preview")
	if _, err := e.DecideProposal(ctx, owner, approved.ID, true); err != nil {
		t.Fatal(err)
	}
	seen, err := e.ListWebSeen(ctx, owner, job.ID, 0, 50)
	if err != nil || seen.Total != 1 || len(seen.Items) != 1 || seen.Items[0].RunID != completed.ID {
		t.Fatalf("published seen history: %+v %v", seen, err)
	}
	other := putSeenFixture(t, e, "another-retained-context", "/projects/older")
	jobBefore, _ := e.State.Get(ctx, "job", job.ID)
	fixture.mu.Lock()
	tasksBefore := len(fixture.tasks)
	fixture.mu.Unlock()
	input := ForgetWebSeenInput{ExpectedRevision: seen.JobRevision, Scope: seen.Scope, Entries: []SeenEntryVersion{{ID: seen.Items[0].ID, Version: seen.Items[0].Version}}, RequestID: "forget-exact-selection", ConfirmForget: true}
	receipt, err := e.ForgetWebSeen(ctx, owner, job.ID, input)
	if err != nil || receipt.Forgotten != 1 || receipt.StalePreviews != 2 || receipt.By != "Owner" {
		t.Fatalf("forget receipt: %+v %v", receipt, err)
	}
	again, err := e.ForgetWebSeen(ctx, owner, job.ID, input)
	if err != nil || again != receipt {
		t.Fatalf("forget retry changed result: %+v %v", again, err)
	}
	changed := input
	changed.ExpectedRevision++
	if _, err = e.ForgetWebSeen(ctx, owner, job.ID, changed); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("request id was reused for different input: %v", err)
	}
	jobAfter, _ := e.State.Get(ctx, "job", job.ID)
	if jobAfter.Version != jobBefore.Version || string(jobAfter.Payload) != string(jobBefore.Payload) {
		t.Fatal("forget changed job policy, revision or schedule")
	}
	if _, err = e.State.Get(ctx, "web_seen", other.ID); err != nil {
		t.Fatal("forget removed another retained context", err)
	}
	for _, id := range []string{pending.ID, approved.ID} {
		row, _ := e.State.Get(ctx, "proposal", id)
		value, _ := store.Decode[proposalRecord](row)
		if row.State != "stale" || !value.PlanDropped {
			t.Fatal("old preview retained authority", value)
		}
		if _, err = e.State.Get(ctx, planKind, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("old plan retained", err)
		}
		if _, err = e.ApplyProposal(ctx, owner, id); err == nil {
			t.Fatal("old preview applied after forget")
		}
	}
	seen, err = e.ListWebSeen(ctx, owner, job.ID, 0, 50)
	if err != nil || seen.Total != 0 || seen.Items == nil {
		t.Fatal("forgotten entry still listed", seen, err)
	}
	fixture.mu.Lock()
	tasksAfter := len(fixture.tasks)
	fixture.mu.Unlock()
	runs, _ := e.ListRuns(ctx, owner, job.ID, "", 0, 50)
	if tasksAfter != tasksBefore || runs.Total != 1 {
		t.Fatal("forget dispatched work")
	}
	for _, file := range fixture.files {
		data, err := os.ReadFile(filepath.Join(e.Options.Roots[0].Path, "models/Site/2026-12/Model", file.name))
		if err != nil || string(data) != file.data {
			t.Fatal("forget changed destination bytes", file.name, err)
		}
	}
	rows, _ := e.State.Scan(ctx, store.Query{Kind: "web_seen_forget", JobID: job.ID})
	if rows.Total != 1 {
		t.Fatal("idempotent forget did not retain one audit", rows)
	}
	audit, _ := store.Decode[webSeenForgetAudit](rows.Items[0])
	if len(audit.Entries) != 1 || audit.Entries[0].RunID != completed.ID || audit.CredentialID != "management" {
		t.Fatal("forget audit lost selected metadata", audit)
	}
	fresh := webPreview(t, e, owner, job, "seen-fresh-after-forget")
	if len(fresh.Preview.Actions.Items) != 1 {
		t.Fatal("fresh preview did not reoffer the forgotten item", fresh)
	}
	if rerun := webRun(t, e, owner, fresh); rerun.State != "succeeded" {
		t.Fatal("explicit rerun did not complete", rerun)
	}
	recompleted, err := e.ListWebSeen(ctx, owner, job.ID, 0, 50)
	if err != nil || recompleted.Total != 1 || recompleted.Items[0].Version <= input.Entries[0].Version {
		t.Fatal("recompletion reset the entry incarnation", recompleted, err)
	}
	oldSelection := input
	oldSelection.RequestID = "old-selection-after-rerun"
	if _, err = e.ForgetWebSeen(ctx, owner, job.ID, oldSelection); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("old selection forgot a newer completion: %v", err)
	}
	if again, err = e.ForgetWebSeen(ctx, owner, job.ID, input); err != nil || again != receipt {
		t.Fatal("lost-response retry did not keep the original receipt after recompletion", again, err)
	}
	stillSeen, _ := e.ListWebSeen(ctx, owner, job.ID, 0, 50)
	if stillSeen.Total != 1 {
		t.Fatal("old receipt or selection removed the new completion")
	}
}

func TestSeenOwnerScopeVersionsAndAtomicRefusals(t *testing.T) {
	e, owner, job, _, _ := setupWeb(t)
	ctx := context.Background()
	_, scope, err := webSeenContext(ctx, e.State, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	first := putSeenFixture(t, e, scope, "/projects/first")
	second := putSeenFixture(t, e, scope, "/projects/second")
	foreign := putSeenFixture(t, e, "different-context", "/projects/foreign")
	page, err := e.ListWebSeen(ctx, owner, job.ID, 1, 1)
	if err != nil || page.Total != 2 || len(page.Items) != 1 || page.Items[0].ID != first.ID || page.Offset != 1 || page.Limit != 1 {
		t.Fatal("seen pagination or context selection", page, err)
	}
	_, token, _ := e.Auth.Create(ctx, "Scoped web reader", []string{"jobs:read", "jobs:run", "runs:read"}, []string{job.ID}, nil)
	agent, _ := e.Auth.Authenticate(ctx, "Bearer "+token)
	input := ForgetWebSeenInput{ExpectedRevision: job.Revision, Scope: scope, Entries: []SeenEntryVersion{first}, RequestID: "owner-seen-forget", ConfirmForget: true}
	if _, err = e.ListWebSeen(ctx, agent, job.ID, 0, 50); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("agent received seen item ids: %v", err)
	}
	if _, err = e.ForgetWebSeen(ctx, agent, job.ID, input); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("agent forgot items: %v", err)
	}
	for _, change := range []func(*ForgetWebSeenInput){
		func(v *ForgetWebSeenInput) { v.ConfirmForget = false },
		func(v *ForgetWebSeenInput) { v.ExpectedRevision++ },
		func(v *ForgetWebSeenInput) { v.Scope = "different-context" },
		func(v *ForgetWebSeenInput) { v.Entries = []SeenEntryVersion{first, foreign} },
		func(v *ForgetWebSeenInput) { v.Entries = []SeenEntryVersion{first, {ID: second.ID, Version: 2}} },
		func(v *ForgetWebSeenInput) { v.Entries = []SeenEntryVersion{first, first} },
	} {
		value := input
		change(&value)
		if _, err = e.ForgetWebSeen(ctx, owner, job.ID, value); err == nil {
			t.Fatalf("unsafe forget accepted: %+v", value)
		}
		if row, err := e.State.Get(ctx, "web_seen", first.ID); err != nil || row.Version != first.Version {
			t.Fatal("refusal partially removed selection", row, err)
		}
	}
	for _, status := range []string{"queued", "running"} {
		restoreFixtureRow(t, e.State, "run", "active-run", job.ID, status, runRecord{View: model.Run{ID: "active-run", JobID: job.ID, State: status}})
		if _, err = e.ForgetWebSeen(ctx, owner, job.ID, input); err == nil {
			t.Fatal("forget ran beside active work", status)
		}
	}
	restoreFixtureRow(t, e.State, "run", "active-run", job.ID, "interrupted", runRecord{View: model.Run{ID: "active-run", JobID: job.ID, State: "interrupted"}})
	// A later preview-index failure must roll back earlier selected deletions.
	restoreFixtureRow(t, e.State, "proposal", "broken-preview", job.ID, "pending", []string{"invalid-record"})
	if _, err = e.ForgetWebSeen(ctx, owner, job.ID, input); err == nil {
		t.Fatal("invalid preview did not abort forget")
	}
	for _, selected := range []SeenEntryVersion{first, second, foreign} {
		if _, err = e.State.Get(ctx, "web_seen", selected.ID); err != nil {
			t.Fatal("failed transaction removed history", selected, err)
		}
	}
	if rows, _ := e.State.Scan(ctx, store.Query{Kind: "web_seen_forget"}); rows.Total != 0 {
		t.Fatal("refused forget retained successful audit")
	}
}

func TestSeenForgetRefusesWhileActualWorkerPreviewIsInFlight(t *testing.T) {
	e, owner, job, fixture, _ := setupWeb(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, scope, _ := webSeenContext(ctx, e.State, job.ID)
	selected := putSeenFixture(t, e, scope, "/projects/already-fetched")
	entered, proceed := make(chan struct{}), make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(proceed) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/v1/tasks" {
			close(entered)
			select {
			case <-proceed:
			case <-r.Context().Done():
				return
			}
		}
		fixture.serve(w, r)
	}))
	defer server.Close()
	client, err := browserworker.New(browserworker.Options{BaseURL: server.URL, Token: fixture.token, SpoolDir: fixture.spool})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	e.Options.Worker = client
	done := make(chan error, 1)
	go func() {
		_, err := e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "concurrent-seen-preview"})
		done <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("worker preview did not start")
	}
	input := ForgetWebSeenInput{ExpectedRevision: job.Revision, Scope: scope, Entries: []SeenEntryVersion{selected}, RequestID: "forget-during-preview", ConfirmForget: true}
	if _, err = e.ForgetWebSeen(ctx, owner, job.ID, input); err == nil {
		t.Fatal("forget overlapped actual provider planning")
	}
	release.Do(func() { close(proceed) })
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if _, err = e.State.Get(ctx, "web_seen", selected.ID); err != nil {
		t.Fatal("refusal removed in-flight preview history", err)
	}
	if _, err = e.ForgetWebSeen(ctx, owner, job.ID, input); err != nil {
		t.Fatal(err)
	}
}

func TestImportV2SeenSkipsImportedItemsAndIsSafeToRepeat(t *testing.T) {
	e, owner, job, fixture, _ := setupWeb(t)
	ctx := context.Background()
	_, scope, err := webSeenContext(ctx, e.State, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	waiting := webPreview(t, e, owner, job, "preview-before-import")
	if len(waiting.Preview.Actions.Items) != 1 {
		t.Fatal("fixture item was not offered before import", waiting)
	}
	fetched := time.Date(2025, 3, 14, 9, 0, 0, 0, time.UTC)
	input := ImportWebSeenInput{ExpectedRevision: job.Revision, Scope: scope, Items: []ImportedSeenItem{
		{ItemID: "/projects/model/", At: &fetched}, // 2.0 kept the page's own path; 3.0 drops the trailing slash
		{ItemID: "/projects/model"},                // the same item twice counts once
		{ItemID: "/projects/other"},
		{ItemID: "not a path"},
		{ItemID: `\projects\windows`},
	}}
	result, err := e.ImportWebSeen(ctx, owner, job.ID, input)
	if err != nil || result.Imported != 2 || result.AlreadyFetched != 0 || result.Skipped != 2 || result.StalePreviews != 1 || result.By != "Owner" {
		t.Fatalf("import result: %+v %v", result, err)
	}
	row, _ := e.State.Get(ctx, "proposal", waiting.ID)
	if row.State != "stale" {
		t.Fatal("a preview made before the import can still be applied", row.State)
	}
	seen, err := e.ListWebSeen(ctx, owner, job.ID, 0, 50)
	if err != nil || seen.Total != 2 {
		t.Fatal("imported items not listed", seen, err)
	}
	for _, item := range seen.Items {
		if item.RunID != ImportedRunID {
			t.Fatal("imported item not marked as from 2.0", item)
		}
		if item.ItemID == "/projects/model" && (item.IssuePeriod != "2025-03" || !item.CompletedAt.Equal(fetched)) {
			t.Fatal("2.0 fetch time not kept", item)
		}
	}
	again, err := e.ImportWebSeen(ctx, owner, job.ID, input)
	if err != nil || again.Imported != 0 || again.AlreadyFetched != 2 || again.Skipped != 2 || again.StalePreviews != 0 {
		t.Fatalf("repeating the import changed history: %+v %v", again, err)
	}
	fresh := webPreview(t, e, owner, job, "preview-after-import")
	if len(fresh.Preview.Actions.Items) != 0 {
		t.Fatal("an imported item was offered again", fresh)
	}
	fixture.mu.Lock()
	last := fixture.tasks[len(fixture.tasks)-1]
	fixture.mu.Unlock()
	if len(last.SeenItemIDs) != 2 {
		t.Fatal("the worker was not told about imported items", last.SeenItemIDs)
	}
	// An item forgotten after import can be imported again.
	forget := ForgetWebSeenInput{ExpectedRevision: job.Revision, Scope: scope, RequestID: "forget-imported", ConfirmForget: true}
	for _, item := range seen.Items {
		forget.Entries = append(forget.Entries, SeenEntryVersion{ID: item.ID, Version: item.Version})
	}
	if _, err = e.ForgetWebSeen(ctx, owner, job.ID, forget); err != nil {
		t.Fatal(err)
	}
	if result, err = e.ImportWebSeen(ctx, owner, job.ID, input); err != nil || result.Imported != 2 {
		t.Fatalf("forgotten items could not be imported again: %+v %v", result, err)
	}
}

func TestImportV2SeenRefusals(t *testing.T) {
	e, owner, job, _, _ := setupWeb(t)
	ctx := context.Background()
	_, scope, _ := webSeenContext(ctx, e.State, job.ID)
	input := ImportWebSeenInput{ExpectedRevision: job.Revision, Scope: scope, Items: []ImportedSeenItem{{ItemID: "/projects/model"}}}
	_, token, _ := e.Auth.Create(ctx, "Scoped web reader", []string{"jobs:read", "jobs:run", "runs:read"}, []string{job.ID}, nil)
	agent, _ := e.Auth.Authenticate(ctx, "Bearer "+token)
	if _, err := e.ImportWebSeen(ctx, agent, job.ID, input); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("agent imported history: %v", err)
	}
	for _, change := range []func(*ImportWebSeenInput){
		func(v *ImportWebSeenInput) { v.ExpectedRevision++ },
		func(v *ImportWebSeenInput) { v.Scope = "different-context" },
		func(v *ImportWebSeenInput) { v.Items = nil },
		func(v *ImportWebSeenInput) { v.Items = make([]ImportedSeenItem, maxSeenItems+1) },
	} {
		value := input
		change(&value)
		if _, err := e.ImportWebSeen(ctx, owner, job.ID, value); err == nil {
			t.Fatalf("unsafe import accepted: revision %d scope %q items %d", value.ExpectedRevision, value.Scope, len(value.Items))
		}
	}
	restoreFixtureRow(t, e.State, "run", "active-run", job.ID, "running", runRecord{View: model.Run{ID: "active-run", JobID: job.ID, State: "running"}})
	if _, err := e.ImportWebSeen(ctx, owner, job.ID, input); err == nil {
		t.Fatal("import ran beside active work")
	}
	if rows, _ := e.State.Scan(ctx, store.Query{Kind: "web_seen"}); rows.Total != 0 {
		t.Fatal("a refused import changed history", rows.Total)
	}
}

func TestImportedItemIDMatchesWorkerIdentity(t *testing.T) {
	for raw, want := range map[string]string{
		"/projects/a":       "/projects/a",
		"/projects/a/":      "/projects/a",
		" /projects/a ":     "/projects/a",
		"/":                 "/",
		"//":                "/",
		"//cdn.example/x/":  "//cdn.example/x",
		"projects/a":        "",
		"/projects/a?x=1":   "",
		"/projects/a#top":   "",
		"/projects/a b":     "",
		`\projects\a`:       "",
		"/projects/​a": "",
		"":                  "",
	} {
		if got := importedItemID(raw); got != want {
			t.Errorf("importedItemID(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSeenListDoesNotRequireDestinationOrWorker(t *testing.T) {
	e, owner, job, _, _ := setupWeb(t)
	ctx := context.Background()
	_, scope, _ := webSeenContext(ctx, e.State, job.ID)
	putSeenFixture(t, e, scope, "/projects/fetched")
	e.Options.Worker = nil
	e.latchRoot("pilot", "disposable fixture unavailable")
	items, err := e.ListWebSeen(ctx, owner, job.ID, -1, 999)
	if err != nil || items.Total != 1 || items.Limit != 200 || items.Offset != 0 || !strings.HasPrefix(items.Items[0].ItemID, "/projects/") {
		t.Fatal("seen list contacted unavailable provider/destination", items, err)
	}
}
