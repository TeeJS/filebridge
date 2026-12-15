package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

var dropNumbers = []browserworker.CollectionNumber{{Prefix: "/drops/drop-", Label: "#"}, {Prefix: "/drops/extra-drop-", Label: "E"}}

func TestCollectionNumber(t *testing.T) {
	for id, want := range map[string]string{
		"/drops/drop-394": "#394", "/drops/drop-394-1": "#394", "/drops/drop-007": "#7",
		"/drops/extra-drop-11-the-song-of-the-satyr-borneo": "E11",
		"/drops/community-drop-3":                           "", "/drops/drop-": "", "/drops": "",
	} {
		if got := collectionNumber(dropNumbers, id); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}

func TestDropsAlreadyInTheFolderAreLeftAlone(t *testing.T) {
	e, owner, job, f, rule := setupWeb(t)
	ctx := context.Background()
	if _, err := e.ListOwnedCollections(ctx, owner, job.ID); err == nil {
		t.Fatal("matched folders without a drop number in the rule")
	}
	rule.Listing.CollectionSelector, rule.Listing.CollectionNumbers = "a.drop", dropNumbers
	rule.PathPattern = "{number} - {collection}/{item}"
	definition, _ := json.Marshal(rule)
	if _, err := e.SaveRule(ctx, owner, rule.ID, definition); err != nil {
		t.Fatal(err)
	}
	list := func() model.OwnedCollections {
		t.Helper()
		view, err := e.ListOwnedCollections(ctx, owner, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	if view := list(); len(view.Items) != 0 {
		t.Fatal("a missing destination holds drops", view.Items)
	}

	// The job fills one drop by itself; that folder must not pass for a finished drop.
	f.items[0].Collection, f.items[0].CollectionID, f.items[0].RelativeFolder = "Wine Culture", "/drops/drop-394-1", "#394 - Wine Culture/Model"
	if result := webRun(t, e, owner, webPreview(t, e, owner, job, "owned-fills-one")); result.State != "succeeded" {
		t.Fatalf("%+v", result)
	}
	models := filepath.Join(e.Options.Roots[0].Path, "models")
	if _, err := os.Stat(filepath.Join(models, "#394 - Wine Culture", "Model", "model.stl")); err != nil {
		t.Fatal("the drop number is not in the folder name", err)
	}

	for _, name := range []string{"#54 - Casino/a", "#060 - Gifts/a", "E11 - The Song of the Satyr/a", "e2 - Extra/a", "#70 - Summertime", "#80-1 - Elven Forest/a", "#X9 - Unknown kind/a", "2023 notes/a"} {
		if err := os.MkdirAll(filepath.Join(models, filepath.FromSlash(name)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	view := list()
	got := []string{}
	for _, item := range view.Items {
		got = append(got, fmt.Sprintf("%s empty=%t filling=%t owned=%t", item.Number, item.Empty, item.Filling, item.Owned))
	}
	want := []string{
		"#54 empty=false filling=false owned=false", "#60 empty=false filling=false owned=false", "#70 empty=true filling=false owned=false",
		"#80 empty=false filling=false owned=false", "#394 empty=false filling=true owned=false",
		"E2 empty=false filling=false owned=false", "E11 empty=false filling=false owned=false",
	}
	if !slices.Equal(got, want) || !slices.Equal(view.Unmatched, []string{"#X9 - Unknown kind", "2023 notes"}) {
		t.Fatalf("%q\nunmatched %q", got, view.Unmatched)
	}

	input := model.OwnedCollectionsInput{ExpectedRevision: view.JobRevision, Scope: view.Scope, Numbers: []string{"#54", "E11", "#54"}}
	agent, _ := testAgent(t, e, job.ID, "Agent")
	if _, err := e.SaveOwnedCollections(ctx, agent, job.ID, input); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("an agent chose which drops to skip", err)
	}
	for _, bad := range []string{"", "054", "e11", "../x"} {
		if _, err := e.SaveOwnedCollections(ctx, owner, job.ID, model.OwnedCollectionsInput{ExpectedRevision: view.JobRevision, Scope: view.Scope, Numbers: []string{bad}}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := e.SaveOwnedCollections(ctx, owner, job.ID, model.OwnedCollectionsInput{ExpectedRevision: view.JobRevision, Scope: "other"}); !errors.Is(err, store.ErrConflict) {
		t.Fatal("saved for another configuration", err)
	}
	if saved, err := e.SaveOwnedCollections(ctx, owner, job.ID, input); err != nil || saved.Owned != 2 {
		t.Fatal(saved, err)
	}
	if err := os.RemoveAll(filepath.Join(models, "#54 - Casino")); err != nil {
		t.Fatal(err)
	}
	if first := list().Items[0]; first.Number != "#54" || !first.Owned || first.Folder != "" {
		t.Fatalf("a remembered drop was lost with its folder: %+v", first)
	}

	webPreview(t, e, owner, job, "owned-are-skipped")
	f.mu.Lock()
	last := f.tasks[len(f.tasks)-1]
	f.mu.Unlock()
	if !slices.Equal(last.OwnedCollections, []string{"#54", "E11"}) {
		t.Fatal("the worker was not told: ", last.OwnedCollections)
	}
	input.Numbers = []string{}
	if saved, err := e.SaveOwnedCollections(ctx, owner, job.ID, input); err != nil || saved.Owned != 0 {
		t.Fatal("the choice cannot be taken back", saved, err)
	}
}
