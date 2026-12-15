package transfer

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// withoutRename2 makes renameat2 answer like Unraid's shfs (FUSE without
// rename2) for the length of the test.
func withoutRename2(t *testing.T, answer error) {
	t.Helper()
	saved := renameat2
	renameat2 = func(int, string, int, string, uint) error { return answer }
	t.Cleanup(func() { renameat2 = saved })
}

func TestRenameFallbackPublishesWhenRename2IsUnsupported(t *testing.T) {
	for _, answer := range []error{unix.EINVAL, unix.ENOSYS, unix.EOPNOTSUPP} {
		t.Run(answer.Error(), func(t *testing.T) {
			withoutRename2(t, answer)
			w, _, _ := setup(t)
			_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip"}, strings.NewReader("new"))
			if err != nil {
				t.Fatalf("write on a filesystem without rename2: %v", err)
			}
			assertContents(t, w.Root, "file.zip", "new")
			files, _ := os.ReadDir(w.Root.Name())
			if len(files) != 1 {
				t.Fatalf("fallback left temporary names behind: %v", files)
			}
		})
	}
}

func TestRenameFallbackReplacesThroughPreservedBackup(t *testing.T) {
	withoutRename2(t, unix.EINVAL)
	w, _, _ := setup(t)
	w.Root.WriteFile("file.zip", []byte("old"), 0600)
	previous, _ := Inspect(w.Root, "file.zip")
	if _, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous}, strings.NewReader("new")); err != nil {
		t.Fatalf("replacement on a filesystem without rename2: %v", err)
	}
	assertContents(t, w.Root, "file.zip", "new")
	files, _ := os.ReadDir(w.Root.Name())
	if len(files) != 1 {
		t.Fatalf("fallback left temporary names behind: %v", files)
	}
}

func TestRenameFallbackNeverReplacesAnExistingName(t *testing.T) {
	withoutRename2(t, unix.EINVAL)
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

func TestRenameRealAnswersDoNotFallBack(t *testing.T) {
	withoutRename2(t, unix.EACCES)
	w, _, _ := setup(t)
	w.Root.WriteFile("a", []byte("stage"), 0600)
	err := renameNoReplace(w.Root, "a", "b")
	if !errors.Is(err, unix.EACCES) {
		t.Fatalf("expected the rename answer unchanged, got %v", err)
	}
	if _, statErr := w.Root.Lstat("b"); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("a refused rename still created the new name")
	}
}

func TestRenameFallbackExplainsRefusedHardLink(t *testing.T) {
	withoutRename2(t, unix.EINVAL)
	saved := linkat
	linkat = func(int, string, int, string, int) error { return unix.EPERM }
	t.Cleanup(func() { linkat = saved })
	w, _, _ := setup(t)
	w.Root.WriteFile("a", []byte("stage"), 0600)
	err := renameNoReplace(w.Root, "a", "b")
	if err == nil || !strings.Contains(err.Error(), "support Hard Links") || !errors.Is(err, unix.EPERM) {
		t.Fatalf("expected an actionable hard-link refusal, got %v", err)
	}
	assertContents(t, w.Root, "a", "stage")
}
