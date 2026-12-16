package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type testJournal struct {
	mu    sync.Mutex
	items map[string]Intent
	fail  string
	hook  func(Intent)
}

func (j *testJournal) Put(_ context.Context, i Intent) error {
	if i.State == j.fail {
		return errors.New("simulated database unavailable")
	}
	j.mu.Lock()
	j.items[i.ID] = i
	j.mu.Unlock()
	if j.hook != nil {
		j.hook(i)
	}
	return nil
}

func (j *testJournal) Pending(context.Context) ([]Intent, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []Intent
	for _, i := range j.items {
		if i.State != "cleaned" && i.State != "needs_review" {
			out = append(out, i)
		}
	}
	return out, nil
}

func setup(t *testing.T) (*Writer, string, *testJournal) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	j := &testJournal{items: map[string]Intent{}}
	return &Writer{Root: root, Journal: j}, dir, j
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

func TestWritesToDifferentPathsDoNotWaitForEachOther(t *testing.T) {
	w, _, _ := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	write := func(name string, source io.Reader) error {
		_, err := w.Write(ctx, Spec{RunID: "run", RootID: "test", RelativePath: name}, source)
		return err
	}
	slow, feed := io.Pipe()
	first := make(chan error, 1)
	go func() { first <- write("drop/big.zip", slow) }()
	if _, err := feed.Write([]byte("first ")); err != nil {
		t.Fatal(err) // returns once the first write is reading
	}
	if err := write("drop/small.zip", strings.NewReader("small")); err != nil {
		t.Fatal("a write waited for another file", err)
	}

	// The same file, also in other capitals, waits; recovery waits for every write.
	second, recovered := make(chan error, 1), make(chan []error, 1)
	go func() { second <- write("Drop/BIG.zip", strings.NewReader("second")) }()
	select {
	case err := <-second:
		t.Fatal("two writes had one path at once", err)
	case <-time.After(50 * time.Millisecond):
	}
	go func() { recovered <- w.Recover(ctx, "test") }()
	select {
	case failures := <-recovered:
		t.Fatal("recovery ran during a write", failures)
	case <-time.After(50 * time.Millisecond):
	}

	if _, err := feed.Write([]byte("half")); err != nil {
		t.Fatal(err)
	}
	feed.Close()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	<-second // refused or kept apart, depending on whether the disk tells capitals apart
	if failures := <-recovered; len(failures) != 0 {
		t.Fatal(failures)
	}
	assertContents(t, w.Root, "drop/big.zip", "first half")
	assertContents(t, w.Root, "drop/small.zip", "small")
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

func TestConcurrentDestinationIsNeverReplaced(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprint(existing), func(t *testing.T) {
			w, _, j := setup(t)
			if existing {
				w.Root.WriteFile("file.zip", []byte("original"), 0600)
			}
			previous, _ := Inspect(w.Root, "file.zip")
			phase := "replacing"
			if existing {
				phase = "preserved"
			}
			j.hook = func(i Intent) {
				if i.State == phase {
					w.Root.WriteFile("file.zip", []byte("concurrent-file"), 0600)
				}
			}
			_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous}, strings.NewReader("download"))
			if err == nil {
				t.Fatal("publication unexpectedly succeeded over a concurrent file")
			}
			assertContents(t, w.Root, "file.zip", "concurrent-file")
			if existing {
				for _, i := range j.items {
					assertContents(t, w.Root, i.backup(), "original")
				}
			}
		})
	}
}

func TestEditDuringBackupIsRetained(t *testing.T) {
	w, _, j := setup(t)
	w.Root.WriteFile("file.zip", []byte("previewed"), 0600)
	previous, _ := Inspect(w.Root, "file.zip")
	j.hook = func(i Intent) {
		if i.State == "replacing" {
			w.Root.WriteFile("file.zip", []byte("edited-late"), 0600)
		}
	}
	_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous}, strings.NewReader("new"))
	if err == nil {
		t.Fatal("accepted a destination edit after its fingerprint check")
	}
	assertContents(t, w.Root, "file.zip", "edited-late")
}

func TestTimestampSurvivesPublicationAndJournalRecovery(t *testing.T) {
	w, _, j := setup(t)
	j.fail = "committed"
	stamp := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", ModifiedAt: stamp}, strings.NewReader("new"))
	if err == nil {
		t.Fatal("expected a simulated journal failure after publication")
	}
	j.fail = ""
	if failures := w.Recover(context.Background(), "test"); len(failures) != 0 {
		t.Fatal(failures)
	}
	info, err := w.Root.Stat("file.zip")
	if err != nil || !info.ModTime().Equal(stamp) {
		t.Fatalf("lost source timestamp: %v, %v", info, err)
	}
}

type pausedReader struct {
	started, release chan struct{}
	done             bool
}

func (r *pausedReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	close(r.started)
	<-r.release
	r.done = true
	return copy(p, "completed"), nil
}

func TestRecoveryWaitsForActiveWriter(t *testing.T) {
	w, _, _ := setup(t)
	r := &pausedReader{started: make(chan struct{}), release: make(chan struct{})}
	writeDone := make(chan error, 1)
	go func() {
		_, err := w.Write(context.Background(), Spec{RunID: "live", RootID: "test", RelativePath: "file.zip"}, r)
		writeDone <- err
	}()
	<-r.started
	recoveryDone := make(chan []error, 1)
	go func() { recoveryDone <- w.Recover(context.Background(), "test") }()
	select {
	case result := <-recoveryDone:
		t.Fatalf("recovery ran during active write: %v", result)
	case <-time.After(30 * time.Millisecond):
	}
	close(r.release)
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	if result := <-recoveryDone; len(result) != 0 {
		t.Fatal(result)
	}
	assertContents(t, w.Root, "file.zip", "completed")
}

func TestSignedSourceErrorsAreRedacted(t *testing.T) {
	w, _, j := setup(t)
	_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip"}, errorReader{})
	if err == nil || strings.Contains(err.Error(), "secret-signature") {
		t.Fatalf("unsafe error: %v", err)
	}
	for _, i := range j.items {
		if strings.Contains(i.Fault, "secret-signature") {
			t.Fatal("secret reached journal")
		}
	}
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) {
	return 0, errors.New("GET https://cdn.example/file?token=secret-signature: connection reset")
}

func TestUnsupportedSafePublicationKeepsOriginalName(t *testing.T) {
	w, _, _ := setup(t)
	w.Root.WriteFile("file.zip", []byte("good"), 0600)
	previous, _ := Inspect(w.Root, "file.zip")
	w.rename = func(*os.Root, string, string) error {
		return errors.New("filesystem does not support no-replace rename")
	}
	_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous}, strings.NewReader("new"))
	if err == nil {
		t.Fatal("expected capability failure")
	}
	assertContents(t, w.Root, "file.zip", "good")
	files, _ := os.ReadDir(w.Root.Name())
	if len(files) != 1 {
		t.Fatalf("capability failure left debris: %v", files)
	}
}

func TestPublishFailureRestoresPreviousName(t *testing.T) {
	w, _, _ := setup(t)
	w.Root.WriteFile("file.zip", []byte("good"), 0600)
	previous, _ := Inspect(w.Root, "file.zip")
	w.rename = func(root *os.Root, old, next string) error {
		if strings.HasSuffix(old, ".part") {
			return errors.New("simulated publication failure")
		}
		return renameNoReplace(root, old, next)
	}
	_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous}, strings.NewReader("new"))
	if err == nil {
		t.Fatal("expected publication failure")
	}
	assertContents(t, w.Root, "file.zip", "good")
}

func TestStalePreviewCannotBecomeCommittedByMatchingBytes(t *testing.T) {
	w, _, j := setup(t)
	w.Root.WriteFile("file.zip", []byte("old"), 0600)
	previous, _ := Inspect(w.Root, "file.zip")
	w.Root.WriteFile("file.zip", []byte("new"), 0600)
	_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous}, strings.NewReader("new"))
	if err == nil {
		t.Fatal("expected stale preview")
	}
	for _, i := range j.items {
		if i.Outcome == "committed" {
			t.Fatal("failed stale preview was marked committed")
		}
	}
}
