package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func TestDropsPerRunAndDelayReachTheWorker(t *testing.T) {
	e, owner, job, f, rule := setupWeb(t)
	ctx := context.Background()
	rule.Listing.CollectionSelector = "a.drop"
	definition, _ := json.Marshal(rule)
	if _, err := e.SaveRule(ctx, owner, rule.ID, definition); err != nil {
		t.Fatal(err)
	}
	draft := job.JobDraft
	web := *draft.Web
	draft.Web = &web
	for _, bad := range []struct{ drops, delay int }{{0, 1}, {1001, 1}, {1, -1}, {1, 601}} {
		web.MaxCollections, web.DelaySeconds = &bad.drops, &bad.delay
		if _, err := e.SaveJob(ctx, owner, job.ID, job.Revision, draft); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	drops, delay := 2, 30
	web.MaxCollections, web.DelaySeconds, web.RandomDelay = &drops, &delay, true
	job, err := e.SaveJob(ctx, owner, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	f.items[0].Collection, f.items[0].CollectionID = "Wine", "/drops/drop-2"
	f.collections = []browserworker.Event{
		{CollectionID: "/drops/drop-3", Collection: "Done", Done: true},
		{CollectionID: "/drops/drop-2", Collection: "Wine"},
	}

	if result := webRun(t, e, owner, webPreview(t, e, owner, job, "drops-first-preview")); result.State != "succeeded" {
		t.Fatalf("%+v", result)
	}
	webPreview(t, e, owner, job, "drops-second-preview")
	f.mu.Lock()
	tasks := slices.Clone(f.tasks)
	f.mu.Unlock()
	if len(tasks) != 3 {
		t.Fatal("tasks: ", len(tasks))
	}
	first, crawl, second := tasks[0], tasks[1], tasks[2]
	if first.MaxCollections != 2 || len(first.DoneCollectionIDs) != 0 || first.Limits.ItemDelayMs != 30000 || first.Limits.FileDelayMs != 30000 {
		t.Fatalf("first preview: %+v", first)
	}
	if crawl.MaxCollections != 0 || fmt.Sprint(crawl.CollectionIDs) != "[/drops/drop-2]" || crawl.Limits.FileDelayMs != 30000 {
		t.Fatalf("run: %+v", crawl)
	}
	if !first.Limits.RandomDelay || !crawl.Limits.RandomDelay {
		t.Fatal("the pauses were not randomized")
	}
	if fmt.Sprint(second.DoneCollectionIDs) != "[/drops/drop-3]" {
		t.Fatalf("a finished drop was not remembered: %+v", second)
	}

	// Forgetting an item opens the finished drops again.
	seen, err := e.ListWebSeen(ctx, owner, job.ID, 0, 10)
	if err != nil || len(seen.Items) != 1 {
		t.Fatal(seen, err)
	}
	if _, err = e.ForgetWebSeen(ctx, owner, job.ID, ForgetWebSeenInput{ExpectedRevision: seen.JobRevision, Scope: seen.Scope, Entries: []SeenEntryVersion{{ID: seen.Items[0].ID, Version: seen.Items[0].Version}}, RequestID: "forget-reopens-drops", ConfirmForget: true}); err != nil {
		t.Fatal(err)
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: webCollectionKind, Limit: 10})
	if err != nil || rows.Total != 0 {
		t.Fatal("finished drops survived forgetting an item", rows.Total, err)
	}
}

func TestWithoutADropLimitNothingChanges(t *testing.T) {
	e, owner, job, f, _ := setupWeb(t)
	webRun(t, e, owner, webPreview(t, e, owner, job, "no-drop-limit"))
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, task := range f.tasks {
		if task.MaxCollections != 0 || task.CollectionIDs != nil || task.DoneCollectionIDs != nil || task.Limits.ItemDelayMs != 1500 || task.Limits.FileDelayMs != 0 {
			t.Fatalf("%+v", task)
		}
	}
}
