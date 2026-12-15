package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func TestBrowseAndCreateFolders(t *testing.T) {
	e, owner := testEngine(t)
	ctx := context.Background()
	base := e.Options.Roots[0].Path
	for _, folder := range []string{"zeta", "Alpha/inner", ".filebridge3-0123.part"} {
		if err := os.MkdirAll(filepath.Join(base, folder), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "private notes.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	names := func(folder string) []string {
		t.Helper()
		list, err := e.ListFolders(ctx, owner, "pilot", folder)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, item := range list.Folders {
			out = append(out, item.Name)
		}
		return out
	}
	if got := names(""); !slices.Equal(got, []string{"Alpha", "zeta"}) {
		t.Fatalf("top folders: %q", got)
	}
	if got := names(`\Alpha\`); !slices.Equal(got, []string{"inner"}) {
		t.Fatalf("subfolders: %q", got)
	}

	created, err := e.CreateFolder(ctx, owner, "pilot", "Alpha", " New Models ")
	if err != nil || created.Path != "Alpha/New Models" {
		t.Fatalf("create: %+v %v", created, err)
	}
	if info, err := os.Stat(filepath.Join(base, "Alpha", "New Models")); err != nil || !info.IsDir() {
		t.Fatal("folder was not created", err)
	}
	for _, name := range []string{"", "a/b", `a\b`, "..", "CON", "what?", "{yyyy}", "New Models", "new models", ".filebridge3-x"} {
		if _, err := e.CreateFolder(ctx, owner, "pilot", "Alpha", name); err == nil {
			t.Errorf("created %q", name)
		}
	}
	if got := names("Alpha"); !slices.Equal(got, []string{"inner", "New Models"}) {
		t.Fatalf("after refusals: %q", got)
	}
	if _, err = e.ListFolders(ctx, owner, "pilot", "missing/deeper"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("missing folder", err)
	}
	if _, err = e.CreateFolder(ctx, owner, "pilot", "missing", "child"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("created inside a missing folder", err)
	}
	if _, err = e.ListFolders(ctx, owner, "pilot", "../state3"); err == nil {
		t.Fatal("browsed outside the storage location")
	}
	if _, err = e.ListFolders(ctx, owner, "pilot", "private notes.txt"); err == nil {
		t.Fatal("a file was listed as a folder")
	}
	if _, err = e.ListFolders(ctx, owner, "nowhere", ""); err == nil {
		t.Fatal("unknown storage location was listed")
	}
}

func TestBrowsingIsTheOwnersAndDoesNotFollowLinks(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	agent, _ := testAgent(t, e, job.ID, "Agent")
	if _, err := e.ListFolders(ctx, agent, "pilot", ""); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent browsed the server", err)
	}
	if _, err := e.CreateFolder(ctx, agent, "pilot", "", "agent-folder"); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent created a folder", err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("creating links needs extra rights on Windows")
	}
	base := e.Options.Roots[0].Path
	if err := os.Mkdir(filepath.Join(base, "real"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	list, err := e.ListFolders(ctx, owner, "pilot", "")
	if err != nil || len(list.Folders) != 1 || list.Folders[0].Name != "real" {
		t.Fatalf("links offered as folders: %+v %v", list, err)
	}
	if _, err = e.ListFolders(ctx, owner, "pilot", "link"); err == nil {
		t.Fatal("a link was followed, but a download there would be refused")
	}
}
