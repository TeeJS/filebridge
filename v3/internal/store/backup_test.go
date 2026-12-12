package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const snapshotSecret = "SECRET_SIGNED_TOKEN"

// populated returns an open store holding a handful of records of several kinds,
// most of them still only in the write-ahead log.
func populated(t *testing.T) (*Store, string, []byte) {
	t.Helper()
	s, directory, key := fixtureStore(t)
	ctx := context.Background()
	err := s.Update(ctx, func(tx *Tx) error {
		for n, kind := range []string{"job", "job", "run", "proposal"} {
			r, _ := Encode(kind, kind+"-"+string(rune('a'+n)), map[string]string{"source": "https://example.test/?token=" + snapshotSecret, "filler": strings.Repeat("x", 4096)})
			r.JobID, r.State = "job-a", "queued"
			if _, err := tx.Put(ctx, r, 0); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, directory, key
}

// snapshot makes one good snapshot in its own directory.
func snapshot(t *testing.T) (file string, key []byte, info SnapshotInfo) {
	t.Helper()
	s, _, key := populated(t)
	file = filepath.Join(t.TempDir(), "state.snapshot")
	info, err := s.Snapshot(context.Background(), file)
	if err != nil {
		t.Fatal(err)
	}
	return file, key, info
}

type fileState struct {
	size  int64
	mtime time.Time
	sum   string
}

func stateOf(t *testing.T, file string) fileState {
	t.Helper()
	info, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return fileState{size: info.Size(), mtime: info.ModTime(), sum: hex.EncodeToString(sum[:])}
}

func listing(t *testing.T, directory string) string {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, ",")
}

// tamper changes a snapshot through an ordinary SQLite connection, as damage or a
// foreign tool would, and leaves no companion file behind.
func tamper(t *testing.T, file string, statements ...string) {
	t.Helper()
	p := filepath.ToSlash(file)
	if runtime.GOOS == "windows" {
		p = "/" + p
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: p}).String())
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			db.Close()
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range snapshotCompanions {
		os.Remove(file + suffix)
	}
}

func TestSnapshotIsACompleteVerifiedCopyThatRestores(t *testing.T) {
	s, directory, key := populated(t)
	ctx := context.Background()
	out := t.TempDir()
	file := filepath.Join(out, "state.snapshot")
	info, err := s.Snapshot(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	// Four records and the key check.
	if info.Records != 5 || info.ByKind["job"] != 2 || info.ByKind["run"] != 1 || info.ByKind["proposal"] != 1 || info.ByKind["internal"] != 1 || info.Schema != 1 {
		t.Fatalf("unexpected snapshot: %+v", info)
	}
	if got := listing(t, out); got != "state.snapshot" {
		t.Fatalf("snapshot directory holds %s", got)
	}
	on := stateOf(t, file)
	if info.Bytes != on.size || info.SHA256 != on.sum {
		t.Fatalf("reported %d/%s, file is %d/%s", info.Bytes, info.SHA256, on.size, on.sum)
	}
	data, _ := os.ReadFile(file)
	if bytes.Contains(data, []byte(snapshotSecret)) || bytes.Contains(data, key) {
		t.Fatal("snapshot holds a secret in plaintext")
	}
	// The source keeps working, and later writes are not in the snapshot.
	later, _ := Encode("job", "later", map[string]string{"added": "after the snapshot"})
	if err := s.Update(ctx, func(tx *Tx) error { _, err := tx.Put(ctx, later, 0); return err }); err != nil {
		t.Fatal(err)
	}
	verified, err := VerifySnapshot(ctx, file, key)
	if err != nil {
		t.Fatal(err)
	}
	if verified.Records != 5 || verified.SHA256 != info.SHA256 || verified.Bytes != info.Bytes {
		t.Fatalf("verification disagrees with the snapshot: %+v vs %+v", verified, info)
	}
	// The source directory was not given a new file by the snapshot.
	for _, name := range strings.Split(listing(t, directory), ",") {
		if !strings.HasPrefix(name, "state.db") && name != "engine.lock" {
			t.Fatalf("snapshot left %s in the state directory", name)
		}
	}
	// Placed as state.db in a new directory, the snapshot opens as the state it copied.
	restored := filepath.Join(t.TempDir(), "state3")
	if err := os.Mkdir(restored, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restored, "state.db"), data, 0600); err != nil {
		t.Fatal(err)
	}
	copyStore, err := Open(ctx, restored, key)
	if err != nil {
		t.Fatal(err)
	}
	defer copyStore.Close()
	got, err := copyStore.Get(ctx, "job", "job-a")
	if err != nil || !bytes.Contains(got.Payload, []byte(snapshotSecret)) || got.JobID != "job-a" || got.State != "queued" || got.Version != 1 {
		t.Fatalf("restored record: %+v, %v", got, err)
	}
	if _, err := copyStore.Get(ctx, "job", "later"); err == nil {
		t.Fatal("snapshot contains a record written after it was taken")
	}
}

func TestSnapshotNeverReplacesAnExistingName(t *testing.T) {
	s, _, _ := populated(t)
	ctx := context.Background()
	out := t.TempDir()
	for name, content := range map[string]string{"has-content": "keep me", "empty": ""} {
		file := filepath.Join(out, name)
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		before := stateOf(t, file)
		if _, err := s.Snapshot(ctx, file); err == nil {
			t.Fatalf("snapshot replaced an existing file (%s)", name)
		}
		if after := stateOf(t, file); after != before {
			t.Fatalf("existing file changed (%s): %+v -> %+v", name, before, after)
		}
	}
	directory := filepath.Join(out, "a-directory")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Snapshot(ctx, directory); err == nil {
		t.Fatal("snapshot accepted a directory as its file")
	}
	missing := filepath.Join(out, "missing", "state.snapshot")
	if _, err := s.Snapshot(ctx, missing); err == nil {
		t.Fatal("snapshot created a missing directory")
	}
	if _, err := os.Lstat(filepath.Join(out, "missing")); !os.IsNotExist(err) {
		t.Fatal("missing directory was created")
	}
	// A name whose companions exist is not a clean place for a snapshot.
	beside := filepath.Join(out, "beside")
	if err := os.WriteFile(beside+"-wal", []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Snapshot(ctx, beside); err == nil {
		t.Fatal("snapshot was written beside an existing -wal file")
	}
	if _, err := os.Lstat(beside); !os.IsNotExist(err) {
		t.Fatal("refused snapshot left its file behind")
	}
	// A dangling link is an existing name too.
	link := filepath.Join(out, "link")
	if err := os.Symlink(filepath.Join(out, "link-target"), link); err != nil {
		t.Skipf("symbolic links are not available here: %v", err)
	}
	if _, err := s.Snapshot(ctx, link); err == nil {
		t.Fatal("snapshot wrote through a link")
	}
	if _, err := os.Lstat(filepath.Join(out, "link-target")); !os.IsNotExist(err) {
		t.Fatal("snapshot created the link's target")
	}
}

func TestSnapshotNeedsAnOpenStore(t *testing.T) {
	s, _, _ := populated(t)
	file := filepath.Join(t.TempDir(), "state.snapshot")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Snapshot(context.Background(), file); err == nil {
		t.Fatal("a closed store produced a snapshot")
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("a failed snapshot left its file behind")
	}
}

func TestVerifySnapshotChangesNothing(t *testing.T) {
	file, key, _ := snapshot(t)
	ctx := context.Background()
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(file, 0600) })
	before, names := stateOf(t, file), listing(t, filepath.Dir(file))
	wrong := make([]byte, 32)
	rand.Read(wrong)
	for round := 0; round < 2; round++ {
		if _, err := VerifySnapshot(ctx, file, key); err != nil {
			t.Fatalf("read-only snapshot failed verification: %v", err)
		}
		if _, err := VerifySnapshot(ctx, file, wrong); err == nil {
			t.Fatal("wrong key verified")
		}
		if after := stateOf(t, file); after != before {
			t.Fatalf("verification changed the snapshot: %+v -> %+v", before, after)
		}
		if got := listing(t, filepath.Dir(file)); got != names {
			t.Fatalf("verification left files behind: %s", got)
		}
	}
}

func TestVerifySnapshotRejectsWrongKeysAndDamage(t *testing.T) {
	ctx := context.Background()
	t.Run("keys", func(t *testing.T) {
		file, key, _ := snapshot(t)
		wrong := make([]byte, 32)
		rand.Read(wrong)
		for name, bad := range map[string][]byte{"another key": wrong, "short key": key[:16], "no key": nil, "long key": append(append([]byte{}, key...), 0)} {
			if _, err := VerifySnapshot(ctx, file, bad); err == nil {
				t.Fatalf("%s verified", name)
			}
		}
	})
	damage := map[string]func(t *testing.T, file string){
		"not a database": func(t *testing.T, file string) {
			if err := os.WriteFile(file, []byte("NOT A DATABASE"), 0600); err != nil {
				t.Fatal(err)
			}
		},
		"empty file": func(t *testing.T, file string) {
			if err := os.WriteFile(file, nil, 0600); err != nil {
				t.Fatal(err)
			}
		},
		"truncated": func(t *testing.T, file string) {
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(file, info.Size()/2); err != nil {
				t.Fatal(err)
			}
		},
		"one record unreadable": func(t *testing.T, file string) {
			tamper(t, file, "UPDATE records SET payload=zeroblob(64) WHERE kind='run'")
		},
		"record moved to another id": func(t *testing.T, file string) {
			tamper(t, file, "UPDATE records SET id='job-renamed' WHERE kind='job' AND id='job-a'")
		},
		"key check removed": func(t *testing.T, file string) {
			tamper(t, file, "DELETE FROM records WHERE kind='internal' AND id='key-check'")
		},
		"records table missing": func(t *testing.T, file string) { tamper(t, file, "DROP TABLE records") },
		"newer schema":          func(t *testing.T, file string) { tamper(t, file, "PRAGMA user_version=2") },
		"uninitialized schema":  func(t *testing.T, file string) { tamper(t, file, "PRAGMA user_version=0") },
	}
	for name, apply := range damage {
		t.Run(name, func(t *testing.T) {
			file, key, _ := snapshot(t)
			apply(t, file)
			before, names := stateOf(t, file), listing(t, filepath.Dir(file))
			if _, err := VerifySnapshot(ctx, file, key); err == nil {
				t.Fatal("damaged snapshot verified")
			}
			if after := stateOf(t, file); after != before {
				t.Fatalf("verification changed the damaged file: %+v -> %+v", before, after)
			}
			if got := listing(t, filepath.Dir(file)); got != names {
				t.Fatalf("verification left files behind: %s", got)
			}
		})
	}
}

func TestFailedSnapshotLeavesItsPartialFileInPlace(t *testing.T) {
	s, _, _ := populated(t)
	file := filepath.Join(t.TempDir(), "state.snapshot")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Snapshot(cancelled, file); err == nil {
		t.Fatal("a cancelled snapshot succeeded")
	}
	// The name was created by this snapshot and is kept for the owner to look at.
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the unfinished snapshot file is gone: %v", err)
	}
	before := stateOf(t, file)
	// It is never reused or cleaned up by a later snapshot.
	if _, err := s.Snapshot(context.Background(), file); err == nil {
		t.Fatal("a later snapshot reused the unfinished file's name")
	}
	if after := stateOf(t, file); after != before {
		t.Fatalf("the unfinished file was changed: %+v -> %+v", before, after)
	}
	// The store itself is unharmed.
	if _, err := s.Snapshot(context.Background(), file+".second"); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotReportsItsDirectoryFlush(t *testing.T) {
	file, key, info := snapshot(t)
	// Whatever this file system can do, verification alone never claims the limit.
	verified, err := VerifySnapshot(context.Background(), file, key)
	if err != nil {
		t.Fatal(err)
	}
	if verified.DirectoryFlushLimited {
		t.Fatal("verification reported a directory flush it never attempts")
	}
	if runtime.GOOS == "linux" && info.DirectoryFlushLimited {
		t.Fatal("a local Linux directory could not be flushed")
	}
}

func TestVerifySnapshotNoticesAChangeWhileItReads(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { snapshotVerifyHook = nil })

	t.Run("same size and time, other content", func(t *testing.T) {
		file, key, _ := snapshot(t)
		info, err := os.Lstat(file)
		if err != nil {
			t.Fatal(err)
		}
		var hookErr error
		snapshotVerifyHook = func(target string) {
			hookErr = func() error {
				handle, err := os.OpenFile(target, os.O_RDWR, 0)
				if err != nil {
					return err
				}
				defer handle.Close()
				// Flip one byte well inside the file, in place.
				at := info.Size() / 2
				one := make([]byte, 1)
				if _, err := handle.ReadAt(one, at); err != nil {
					return err
				}
				one[0] ^= 0xff
				if _, err := handle.WriteAt(one, at); err != nil {
					return err
				}
				if err := handle.Close(); err != nil {
					return err
				}
				return os.Chtimes(target, info.ModTime(), info.ModTime())
			}()
		}
		_, err = VerifySnapshot(ctx, file, key)
		snapshotVerifyHook = nil
		if hookErr != nil {
			t.Fatalf("could not change the file: %v", hookErr)
		}
		after, statErr := os.Lstat(file)
		if statErr != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
			t.Fatalf("the change did not keep size and time: %v", statErr)
		}
		if err == nil {
			t.Fatal("a same-size, same-time content change went unnoticed")
		}
	})

	t.Run("replaced by another file", func(t *testing.T) {
		file, key, _ := snapshot(t)
		info, err := os.Lstat(file)
		if err != nil {
			t.Fatal(err)
		}
		// A byte-identical copy with the same time: only its identity differs.
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		twin := filepath.Join(t.TempDir(), "twin")
		if err := os.WriteFile(twin, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(twin, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		var hookErr error
		snapshotVerifyHook = func(target string) { hookErr = os.Rename(twin, target) }
		_, err = VerifySnapshot(ctx, file, key)
		snapshotVerifyHook = nil
		if hookErr != nil {
			// Where an open file cannot be replaced, the open handle is the protection.
			t.Skipf("this platform refuses to replace a file that is open: %v", hookErr)
		}
		if err == nil {
			t.Fatal("a replaced snapshot verified")
		}
	})

	t.Run("replaced by a link", func(t *testing.T) {
		file, key, _ := snapshot(t)
		moved := file + ".moved"
		var hookErr error
		snapshotVerifyHook = func(target string) {
			if hookErr = os.Rename(target, moved); hookErr == nil {
				hookErr = os.Symlink(moved, target)
			}
		}
		_, err := VerifySnapshot(ctx, file, key)
		snapshotVerifyHook = nil
		if hookErr != nil {
			t.Skipf("this platform refuses the swap: %v", hookErr)
		}
		if err == nil {
			t.Fatal("a snapshot swapped for a link verified")
		}
	})

	t.Run("companion appears", func(t *testing.T) {
		file, key, _ := snapshot(t)
		snapshotVerifyHook = func(target string) { os.WriteFile(target+"-wal", nil, 0600) }
		_, err := VerifySnapshot(ctx, file, key)
		snapshotVerifyHook = nil
		if err == nil {
			t.Fatal("a snapshot that gained a -wal file verified")
		}
	})
}

func TestVerifySnapshotRejectsRecordsTheStoreCouldNotReadBack(t *testing.T) {
	ctx := context.Background()
	cases := map[string]string{
		"version zero":              "UPDATE records SET version=0 WHERE kind='run'",
		"negative version":          "UPDATE records SET version=-3 WHERE kind='run'",
		"version is text":           "UPDATE records SET version='next' WHERE kind='run'",
		"creation time not a time":  "UPDATE records SET created_at='yesterday' WHERE kind='run'",
		"creation time other shape": "UPDATE records SET created_at='2026-01-02 03:04:05' WHERE kind='run'",
		"creation time is a number": "UPDATE records SET created_at=1767322245 WHERE kind='run'",
		"column renamed":            "ALTER TABLE records RENAME COLUMN job_id TO owner_id",
	}
	for name, statement := range cases {
		t.Run(name, func(t *testing.T) {
			file, key, _ := snapshot(t)
			tamper(t, file, statement)
			before, names := stateOf(t, file), listing(t, filepath.Dir(file))
			if _, err := VerifySnapshot(ctx, file, key); err == nil {
				t.Fatal("a snapshot the store could not read back verified")
			}
			if after := stateOf(t, file); after != before {
				t.Fatalf("verification changed the file: %+v -> %+v", before, after)
			}
			if got := listing(t, filepath.Dir(file)); got != names {
				t.Fatalf("verification left files behind: %s", got)
			}
		})
	}
	// The same field values a healthy store writes do verify, so the checks above
	// fail for their own reason.
	file, key, _ := snapshot(t)
	tamper(t, file, "UPDATE records SET version=7, job_id='', state='' WHERE kind='run'")
	if _, err := VerifySnapshot(ctx, file, key); err != nil {
		t.Fatalf("a well-formed record was refused: %v", err)
	}
}

func TestVerifySnapshotRejectsCompanionsLinksAndNonFiles(t *testing.T) {
	ctx := context.Background()
	for _, suffix := range snapshotCompanions {
		t.Run("companion "+suffix, func(t *testing.T) {
			file, key, _ := snapshot(t)
			if err := os.WriteFile(file+suffix, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := VerifySnapshot(ctx, file, key); err == nil {
				t.Fatalf("snapshot with a %s file verified", suffix)
			}
			if info, err := os.Lstat(file + suffix); err != nil || info.Size() != 0 {
				t.Fatalf("companion file was touched: %v", err)
			}
		})
	}
	file, key, _ := snapshot(t)
	directory := filepath.Dir(file)
	if _, err := VerifySnapshot(ctx, directory, key); err == nil {
		t.Fatal("a directory verified")
	}
	if _, err := VerifySnapshot(ctx, filepath.Join(directory, "missing"), key); err == nil {
		t.Fatal("a missing file verified")
	}
	if got := listing(t, directory); got != "state.snapshot" {
		t.Fatalf("verification created files: %s", got)
	}
	link := filepath.Join(directory, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Skipf("symbolic links are not available here: %v", err)
	}
	if _, err := VerifySnapshot(ctx, link, key); err == nil {
		t.Fatal("a link to a snapshot verified")
	}
}
