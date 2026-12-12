package browserworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func sum(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

// spoolClient returns a client rooted at a fresh spool with the test task's folder.
func spoolClient(t *testing.T) (*Client, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, testTask), 0o750); err != nil {
		t.Fatal(err)
	}
	client, err := New(Options{BaseURL: "http://127.0.0.1:1", Token: testToken, SpoolDir: root})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Registered after TempDir, so the root handle is closed before the folder is removed.
	t.Cleanup(func() { _ = client.Close() })
	return client, root
}

func stagedEvent(content []byte) Event {
	return Event{Type: EventFileStaged, TaskID: testTask, ItemID: alpha, Filename: "parts.zip", RelativeStagedPath: stagedPath, Bytes: int64(len(content)), SHA256: sum(content)}
}

func writeStaged(t *testing.T, root string, content []byte) string {
	t.Helper()
	name := filepath.Join(root, testTask, "i0001-f001")
	if err := os.WriteFile(name, content, 0o640); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestCopyArtifactVerifiesAndCopies(t *testing.T) {
	client, root := spoolClient(t)
	content := bytes.Repeat([]byte("blaster parts "), 5000)
	writeStaged(t, root, content)

	var out bytes.Buffer
	artifact, err := client.CopyArtifact(context.Background(), testTask, stagedEvent(content), &out)
	if err != nil {
		t.Fatalf("CopyArtifact: %v", err)
	}
	if !bytes.Equal(out.Bytes(), content) {
		t.Fatalf("copied %d bytes, want %d identical bytes", out.Len(), len(content))
	}
	if artifact.TaskID != testTask || artifact.FileID != "i0001-f001" || artifact.Bytes != int64(len(content)) || artifact.SHA256 != sum(content) {
		t.Fatalf("unexpected artifact: %+v", artifact)
	}
	verified, err := client.VerifyArtifact(context.Background(), testTask, stagedEvent(content))
	if err != nil || verified != artifact {
		t.Fatalf("VerifyArtifact: %+v %v", verified, err)
	}
}

func TestCopyArtifactAcceptsAnEmptyFile(t *testing.T) {
	client, root := spoolClient(t)
	writeStaged(t, root, nil)
	artifact, err := client.VerifyArtifact(context.Background(), testTask, stagedEvent(nil))
	if err != nil || artifact.Bytes != 0 {
		t.Fatalf("empty file: %+v %v", artifact, err)
	}
}

func TestCopyArtifactRefusesMismatches(t *testing.T) {
	client, root := spoolClient(t)
	content := []byte("the real file")
	writeStaged(t, root, content)
	ctx := context.Background()

	shorter := stagedEvent(content)
	shorter.Bytes--
	_, err := client.VerifyArtifact(ctx, testTask, shorter)
	wantKind(t, err, KindArtifact)

	longer := stagedEvent(content)
	longer.Bytes++
	_, err = client.VerifyArtifact(ctx, testTask, longer)
	wantKind(t, err, KindArtifact)

	// Same size, different content: only the recomputed hash can tell.
	swapped := stagedEvent([]byte("the fake file"))
	var out bytes.Buffer
	_, err = client.CopyArtifact(ctx, testTask, swapped, &out)
	wantKind(t, err, KindArtifact)

	missing := stagedEvent(content)
	missing.RelativeStagedPath = testTask + "/i0002-f001"
	_, err = client.VerifyArtifact(ctx, testTask, missing)
	wantKind(t, err, KindArtifact)
}

func TestCopyArtifactOpensOnlyTheDerivedPath(t *testing.T) {
	client, root := spoolClient(t)
	content := []byte("the real file")
	writeStaged(t, root, content)
	otherTask := "ffffffffffffffffffffffffffffffff"
	if err := os.Mkdir(filepath.Join(root, otherTask), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, otherTask, "i0001-f001"), content, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, testTask, "notes.txt"), content, 0o640); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	paths := []string{
		otherTask + "/i0001-f001",
		testTask + "/../" + otherTask + "/i0001-f001",
		testTask + "/notes.txt",
		testTask + "/.filebridge-task.json",
		testTask + "/scratch/i0001-f001",
		testTask + `\i0001-f001`,
		"/" + testTask + "/i0001-f001",
		"i0001-f001",
		"",
	}
	for _, path := range paths {
		event := stagedEvent(content)
		event.RelativeStagedPath = path
		var out bytes.Buffer
		_, err := client.CopyArtifact(ctx, testTask, event, &out)
		if KindOf(err) != KindRequest || out.Len() != 0 {
			t.Errorf("path %q: want a request error and nothing copied, got %v (%d bytes)", path, err, out.Len())
		}
	}

	// The event must be a file-staged event of the same task.
	wrongType := stagedEvent(content)
	wrongType.Type = EventItemDone
	_, err := client.VerifyArtifact(ctx, testTask, wrongType)
	wantKind(t, err, KindRequest)
	wrongTask := stagedEvent(content)
	wrongTask.TaskID = otherTask
	_, err = client.VerifyArtifact(ctx, testTask, wrongTask)
	wantKind(t, err, KindRequest)
	_, err = client.VerifyArtifact(ctx, "../"+testTask, stagedEvent(content))
	wantKind(t, err, KindRequest)
	badHash := stagedEvent(content)
	badHash.SHA256 = "abc"
	_, err = client.VerifyArtifact(ctx, testTask, badHash)
	wantKind(t, err, KindRequest)
	_, err = client.CopyArtifact(ctx, testTask, stagedEvent(content), nil)
	wantKind(t, err, KindRequest)
}

func TestCopyArtifactRefusesAFolderInPlaceOfAFile(t *testing.T) {
	client, root := spoolClient(t)
	if err := os.Mkdir(filepath.Join(root, testTask, "i0001-f001"), 0o750); err != nil {
		t.Fatal(err)
	}
	_, err := client.VerifyArtifact(context.Background(), testTask, stagedEvent(nil))
	wantKind(t, err, KindArtifact)
}

func TestCopyArtifactRefusesAMissingTaskFolder(t *testing.T) {
	client, root := spoolClient(t)
	if err := os.Remove(filepath.Join(root, testTask)); err != nil {
		t.Fatal(err)
	}
	_, err := client.VerifyArtifact(context.Background(), testTask, stagedEvent(nil))
	wantKind(t, err, KindArtifact)
}

func TestCopyArtifactRefusesALinkToAFileOutsideTheSpool(t *testing.T) {
	client, root := spoolClient(t)
	secret := []byte("engine key material")
	outside := filepath.Join(t.TempDir(), "secret.bin")
	if err := os.WriteFile(outside, secret, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, testTask, "i0001-f001")); err != nil {
		t.Skipf("symbolic links are not available here: %v", err)
	}
	// The event matches the outside file exactly, so only the link refusal stops it.
	var out bytes.Buffer
	_, err := client.CopyArtifact(context.Background(), testTask, stagedEvent(secret), &out)
	wantKind(t, err, KindArtifact)
	if out.Len() != 0 {
		t.Fatalf("%d bytes of a file outside the spool were copied", out.Len())
	}
}

func TestCopyArtifactRefusesALinkToAFileInsideTheSpool(t *testing.T) {
	client, root := spoolClient(t)
	content := []byte("another task's file")
	otherTask := "ffffffffffffffffffffffffffffffff"
	if err := os.Mkdir(filepath.Join(root, otherTask), 0o750); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, otherTask, "i0001-f001")
	if err := os.WriteFile(target, content, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, testTask, "i0001-f001")); err != nil {
		t.Skipf("symbolic links are not available here: %v", err)
	}
	_, err := client.VerifyArtifact(context.Background(), testTask, stagedEvent(content))
	wantKind(t, err, KindArtifact)
}

func TestCopyArtifactRefusesALinkedTaskFolder(t *testing.T) {
	client, root := spoolClient(t)
	content := []byte("outside content")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "i0001-f001"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, testTask)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, testTask)); err != nil {
		t.Skipf("symbolic links are not available here: %v", err)
	}
	var out bytes.Buffer
	_, err := client.CopyArtifact(context.Background(), testTask, stagedEvent(content), &out)
	wantKind(t, err, KindArtifact)
	if out.Len() != 0 {
		t.Fatalf("%d bytes were copied through a linked task folder", out.Len())
	}
}

func TestCopyArtifactNeedsASpoolAndHonoursCancellation(t *testing.T) {
	bare, err := New(Options{BaseURL: "http://127.0.0.1:1", Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	defer bare.Close()
	_, err = bare.VerifyArtifact(context.Background(), testTask, stagedEvent(nil))
	wantKind(t, err, KindConfig)

	client, root := spoolClient(t)
	content := bytes.Repeat([]byte("x"), 1<<20)
	writeStaged(t, root, content)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	_, err = client.CopyArtifact(ctx, testTask, stagedEvent(content), &out)
	wantKind(t, err, KindCancelled)
	if !errors.Is(err, context.Canceled) || out.Len() != 0 {
		t.Fatalf("a cancelled copy must stop before writing: %v (%d bytes)", err, out.Len())
	}
}

var errDiskFull = errors.New("disk full")

// failingWriter stands in for a destination staging file that runs out of space.
type failingWriter struct{ after int }

func (w *failingWriter) Write(data []byte) (int, error) {
	if w.after <= 0 {
		return 0, errDiskFull
	}
	w.after--
	return len(data), nil
}

func TestCopyArtifactReturnsTheDestinationsOwnError(t *testing.T) {
	client, root := spoolClient(t)
	content := bytes.Repeat([]byte("y"), 256<<10)
	writeStaged(t, root, content)
	_, err := client.CopyArtifact(context.Background(), testTask, stagedEvent(content), &failingWriter{after: 1})
	if !errors.Is(err, errDiskFull) || KindOf(err) != "" {
		t.Fatalf("a destination failure must come back unchanged, not as a spool fault: %v", err)
	}
}
