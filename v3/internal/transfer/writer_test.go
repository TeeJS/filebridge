package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type testJournal struct {
	items map[string]Intent
	fail  string
}

func (j *testJournal) Put(_ context.Context, i Intent) error {
	if i.State == j.fail {
		return errors.New("simulated database unavailable")
	}
	j.items[i.ID] = i
	return nil
}

func (j *testJournal) Pending(context.Context) ([]Intent, error) {
	var out []Intent
	for _, i := range j.items {
		if i.State != "cleaned" {
			out = append(out, i)
		}
	}
	return out, nil
}

func setup(t *testing.T) (Writer, string, *testJournal) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	j := &testJournal{items: map[string]Intent{}}
	return Writer{Root: root, Journal: j}, dir, j
}

func digest(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}

func assertContents(t *testing.T, root *os.Root, name, want string) {
	t.Helper()
	b, err := root.ReadFile(name)
	if err != nil || string(b) != want {
		t.Fatalf("%s: got %q, %v; want %q", name, b, err, want)
	}
}

func TestVerifiedReplacementAndNoRecoveryDebris(t *testing.T) {
	w, _, j := setup(t)
	if err := w.Root.WriteFile("model.zip", []byte("old-good-copy"), 0600); err != nil {
		t.Fatal(err)
	}
	previous, err := Inspect(w.Root, "model.zip")
	if err != nil {
		t.Fatal(err)
	}
	n := int64(len("new-good-copy"))
	result, err := w.Write(context.Background(), Spec{RunID: "run-1", RootID: "test", RelativePath: "model.zip", Destination: previous, ExpectedBytes: &n, ExpectedSHA256: digest("new-good-copy")}, strings.NewReader("new-good-copy"))
	if err != nil || result.SHA256 != digest("new-good-copy") || result.Bytes != n {
		t.Fatalf("result %+v, error %v", result, err)
	}
	assertContents(t, w.Root, "model.zip", "new-good-copy")
	if item := j.items[result.IntentID]; item.State != "cleaned" || item.Outcome != "committed" {
		t.Fatalf("unexpected final intent: %+v", item)
	}
	files, _ := os.ReadDir(w.Root.Name())
	if len(files) != 1 {
		t.Fatalf("unexpected recovery debris: %+v", files)
	}
}

func TestRejectedDownloadsPreservePreviousFile(t *testing.T) {
	for name, source := range map[string]io.Reader{
		"checksum mismatch":  strings.NewReader("wrong"),
		"source interrupted": &failingReader{},
		"too many bytes":     strings.NewReader("much-longer-than-expected"),
	} {
		t.Run(name, func(t *testing.T) {
			w, _, _ := setup(t)
			w.Root.WriteFile("file.zip", []byte("good"), 0600)
			previous, _ := Inspect(w.Root, "file.zip")
			n := int64(5)
			_, err := w.Write(context.Background(), Spec{RunID: "failed", RootID: "test", RelativePath: "file.zip", Destination: previous, ExpectedBytes: &n, ExpectedSHA256: digest("right")}, source)
			if err == nil {
				t.Fatal("expected failed download")
			}
			assertContents(t, w.Root, "file.zip", "good")
			if failures := w.Recover(context.Background(), "test"); len(failures) != 0 {
				t.Fatal(failures)
			}
			assertContents(t, w.Root, "file.zip", "good")
		})
	}
}

type failingReader struct{ read bool }

func (r *failingReader) Read(b []byte) (int, error) {
	if r.read {
		return 0, errors.New("connection interrupted")
	}
	r.read = true
	return copy(b, "partial"), nil
}

func TestChangedDestinationRequiresNewPreview(t *testing.T) {
	w, _, _ := setup(t)
	w.Root.WriteFile("file.zip", []byte("previewed"), 0600)
	previous, _ := Inspect(w.Root, "file.zip")
	w.Root.WriteFile("file.zip", []byte("changed-by-another-program"), 0600)
	_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous}, strings.NewReader("new"))
	if err == nil || !strings.Contains(err.Error(), "changed since preview") {
		t.Fatalf("expected stale-preview rejection: %v", err)
	}
	assertContents(t, w.Root, "file.zip", "changed-by-another-program")
}

func TestNoJournalMeansNoWrite(t *testing.T) {
	w, _, j := setup(t)
	j.fail = "writing"
	_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip"}, strings.NewReader("new"))
	if err == nil {
		t.Fatal("expected database failure")
	}
	files, _ := os.ReadDir(w.Root.Name())
	if len(files) != 0 {
		t.Fatal("created a file without durable intent")
	}
}

func TestCrashRecoveryAtFilesystemCommitBoundaries(t *testing.T) {
	for _, phase := range []string{"partial", "prior-renamed", "new-renamed", "committed-but-modified"} {
		t.Run(phase, func(t *testing.T) {
			w, _, j := setup(t)
			i := Intent{ID: "aabbccddeeff00112233445566778899", RunID: "crashed", RootID: "test", RelativePath: "file.zip", State: "writing"}
			w.Root.WriteFile("unrelated.part", []byte("unrelated"), 0600)
			switch phase {
			case "partial":
				w.Root.WriteFile("file.zip", []byte("old"), 0600)
				w.Root.WriteFile(i.stage(), []byte("half"), 0600)
			case "prior-renamed":
				i.State, i.SHA256 = "replacing", digest("new")
				w.Root.WriteFile(i.backup(), []byte("old"), 0600)
				w.Root.WriteFile(i.stage(), []byte("new"), 0600)
			case "new-renamed":
				i.State, i.SHA256 = "replacing", digest("new")
				w.Root.WriteFile(i.backup(), []byte("old"), 0600)
				w.Root.WriteFile("file.zip", []byte("new"), 0600)
			case "committed-but-modified":
				i.State, i.Outcome, i.SHA256 = "committed", "committed", digest("new")
				w.Root.WriteFile(i.backup(), []byte("old"), 0600)
				w.Root.WriteFile("file.zip", []byte("external edit"), 0600)
			}
			j.items[i.ID] = i
			failures := w.Recover(context.Background(), "test")
			if phase == "committed-but-modified" {
				if len(failures) != 1 {
					t.Fatalf("expected a preserved conflict: %v", failures)
				}
				assertContents(t, w.Root, "file.zip", "external edit")
				assertContents(t, w.Root, i.backup(), "old")
			} else {
				if len(failures) != 0 {
					t.Fatal(failures)
				}
				want := "old"
				if phase == "new-renamed" {
					want = "new"
				}
				assertContents(t, w.Root, "file.zip", want)
			}
			assertContents(t, w.Root, "unrelated.part", "unrelated")
		})
	}
}

func TestEscapeAndSymlinkAreRejected(t *testing.T) {
	w, dir, _ := setup(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Skipf("symlink privilege unavailable; Linux CI exercises this boundary: %v", err)
	}
	_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "escape/outside.zip"}, strings.NewReader("bad"))
	if err == nil {
		t.Fatal("accepted symlink escape")
	}
	if _, err := os.Stat(filepath.Join(outside, "outside.zip")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("write escaped the root")
	}
}

func TestCancellationPreservesExistingDestination(t *testing.T) {
	w, _, _ := setup(t)
	w.Root.WriteFile("file.zip", []byte("good"), 0600)
	previous, _ := Inspect(w.Root, "file.zip")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := w.Write(ctx, Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous}, strings.NewReader("bad"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation: %v", err)
	}
	assertContents(t, w.Root, "file.zip", "good")
}

func TestLegacyRecoveryFileBlocksNewWrite(t *testing.T) {
	w, _, _ := setup(t)
	w.Root.WriteFile("file.zip.~fsync-old", []byte("only-good-copy"), 0600)
	_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip"}, strings.NewReader("new"))
	if err == nil || !strings.Contains(err.Error(), "legacy recovery") {
		t.Fatalf("expected legacy recovery block: %v", err)
	}
	assertContents(t, w.Root, "file.zip.~fsync-old", "only-good-copy")
	if _, err := w.Root.Stat("file.zip"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created a file before reconciling the old recovery copy")
	}
}
