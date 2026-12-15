package transfer

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// likeUnraid makes renameat2 answer like Unraid's shfs (FUSE without rename2)
// and counts the calls, so a test can show the normal path never needs it.
func likeUnraid(t *testing.T) *int {
	t.Helper()
	calls := 0
	saved := renameat2
	renameat2 = func(int, string, int, string, uint) error { calls++; return unix.EINVAL }
	t.Cleanup(func() { renameat2 = saved })
	return &calls
}

func withoutHardLinks(t *testing.T, answer error) {
	t.Helper()
	saved := linkat
	linkat = func(int, string, int, string, int) error { return answer }
	t.Cleanup(func() { linkat = saved })
}

func onlyFinalName(t *testing.T, w *Writer) {
	t.Helper()
	files, _ := os.ReadDir(w.Root.Name())
	if len(files) != 1 {
		t.Fatalf("temporary names were left behind: %v", files)
	}
}

func TestPublishesNewFileOnUnraidShareWithoutTryingRename2(t *testing.T) {
	calls := likeUnraid(t)
	w, _, _ := setup(t)
	if _, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip"}, strings.NewReader("new")); err != nil {
		t.Fatalf("write on an Unraid-like share: %v", err)
	}
	assertContents(t, w.Root, "file.zip", "new")
	onlyFinalName(t, w)
	if *calls != 0 {
		t.Fatalf("renameat2 was tried %d time(s) although hard links work", *calls)
	}
}

func TestReplacesThroughPreservedBackupOnUnraidShare(t *testing.T) {
	calls := likeUnraid(t)
	w, _, _ := setup(t)
	w.Root.WriteFile("file.zip", []byte("old"), 0600)
	previous, _ := Inspect(w.Root, "file.zip")
	if _, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous}, strings.NewReader("new")); err != nil {
		t.Fatalf("replacement on an Unraid-like share: %v", err)
	}
	assertContents(t, w.Root, "file.zip", "new")
	onlyFinalName(t, w)
	if *calls != 0 {
		t.Fatalf("renameat2 was tried %d time(s) although hard links work", *calls)
	}
}

func TestHardLinkNeverReplacesAnExistingName(t *testing.T) {
	w, _, _ := setup(t)
	w.Root.WriteFile("a", []byte("stage"), 0600)
	w.Root.WriteFile("b", []byte("someone else's"), 0600)
	err := renameNoReplace(w.Root, "a", "b")
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected an exists refusal, got %v", err)
	}
	assertContents(t, w.Root, "a", "stage")
	assertContents(t, w.Root, "b", "someone else's")
}

func TestWithoutHardLinksUsesNoReplaceRename(t *testing.T) {
	w, dir, _ := setup(t)
	// The rename fallback needs a file system that has renameat2(RENAME_NOREPLACE).
	// CI also runs this package on FUSE (as on Unraid), which has none.
	w.Root.WriteFile("probe", nil, 0600)
	if err := unix.Renameat2(unix.AT_FDCWD, dir+"/probe", unix.AT_FDCWD, dir+"/probe-next", unix.RENAME_NOREPLACE); rename2Unsupported(err) {
		t.Skipf("this file system has no no-replace rename: %v", err)
	}
	w.Root.Remove("probe-next")
	withoutHardLinks(t, unix.EPERM)
	if _, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip"}, strings.NewReader("new")); err != nil {
		t.Fatalf("write without hard links: %v", err)
	}
	assertContents(t, w.Root, "file.zip", "new")
	onlyFinalName(t, w)

	w.Root.WriteFile("a", []byte("stage"), 0600)
	w.Root.WriteFile("b", []byte("someone else's"), 0600)
	if err := renameNoReplace(w.Root, "a", "b"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("rename fallback did not refuse an existing name: %v", err)
	}
	assertContents(t, w.Root, "b", "someone else's")
}

func TestRealLinkAnswersDoNotFallBack(t *testing.T) {
	calls := likeUnraid(t)
	withoutHardLinks(t, unix.EACCES)
	w, _, _ := setup(t)
	w.Root.WriteFile("a", []byte("stage"), 0600)
	err := renameNoReplace(w.Root, "a", "b")
	if !errors.Is(err, unix.EACCES) {
		t.Fatalf("expected the link answer unchanged, got %v", err)
	}
	if *calls != 0 {
		t.Fatal("a real link refusal fell through to renameat2")
	}
	if _, statErr := w.Root.Lstat("b"); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("a refused publication still created the new name")
	}
}

func TestNeitherHardLinkNorRename2NamesTheUnraidSetting(t *testing.T) {
	likeUnraid(t)
	withoutHardLinks(t, unix.EPERM)
	w, _, _ := setup(t)
	w.Root.WriteFile("a", []byte("stage"), 0600)
	err := renameNoReplace(w.Root, "a", "b")
	if err == nil || !strings.Contains(err.Error(), "support Hard Links") || !errors.Is(err, unix.EINVAL) {
		t.Fatalf("expected an actionable refusal, got %v", err)
	}
	assertContents(t, w.Root, "a", "stage")
}
