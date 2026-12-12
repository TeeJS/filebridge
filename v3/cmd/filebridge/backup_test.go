package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/secrets"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

const backupTestSecret = "private-source-token-never-in-backup-plaintext"

func (in install) backupArgs(out string) []string {
	return []string{"state-backup", "--data-dir", in.data, "--key-file", in.key, "--admin-token-file", in.admin, "--out", out}
}
func (in install) verifyArgs(from string) []string {
	return []string{"state-verify", "--key-file", in.key, "--from", from}
}

func backupFixture(t *testing.T) (install, string) {
	t.Helper()
	in := newInstall(t)
	if err := in.enroll(t); err != nil {
		t.Fatal(err)
	}
	key, _ := secrets.Read(in.key, 32)
	state, err := store.Open(context.Background(), in.data, key)
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(context.Background(), func(tx *store.Tx) error {
		r, _ := store.Encode("job", "fixture-job", map[string]string{"source": "https://example.test/?token=" + backupTestSecret})
		_, err := tx.Put(context.Background(), r, 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Close(); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(in.base, "backup-one")
	if err = run(context.Background(), in.backupArgs(out)); err != nil {
		t.Fatal(err)
	}
	return in, out
}

func TestStateBackupAndReadOnlyVerification(t *testing.T) {
	in, out := backupFixture(t)
	if got := strings.Join(names(t, out), ","); got != "manifest.json,state.db" {
		t.Fatal("backup included extra files", got)
	}
	key, _ := secrets.Read(in.key, 32)
	admin, _ := secrets.Read(in.admin, 1024)
	for _, name := range []string{"state.db", "manifest.json"} {
		path := filepath.Join(out, name)
		data, _ := os.ReadFile(path)
		if bytes.Contains(data, key) || bytes.Contains(data, bytes.TrimSpace(admin)) || bytes.Contains(data, []byte(backupTestSecret)) {
			t.Fatal("backup leaked plaintext secret", name)
		}
		if runtime.GOOS != "windows" {
			info, _ := os.Stat(path)
			if info.Mode().Perm() != 0600 {
				t.Fatal("backup mode", info.Mode())
			}
		}
		age(t, path)
	}
	manifest, info, err := verifyBackup(context.Background(), out, key)
	if err != nil || manifest.Counts["job"] != 1 || info.ByKind["root_binding"] != 1 || manifest.Records != info.Records {
		t.Fatal(manifest, info, err)
	}
	beforeDB, beforeManifest, beforeListing := look(t, filepath.Join(out, "state.db")), look(t, filepath.Join(out, "manifest.json")), look(t, out)
	// The original store may be open; verifying a separate finished backup takes no lock.
	original, err := store.Open(context.Background(), in.data, key)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	for i := 0; i < 2; i++ {
		if err = run(context.Background(), in.verifyArgs(out)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FILEBRIDGE_DATA_DIR", filepath.Join(in.base, "unrelated-state"))
	t.Setenv("FILEBRIDGE_TIME_ZONE", "invalid-unrelated-time-zone")
	t.Setenv("FILEBRIDGE_PUBLIC_URL", "invalid-unrelated-url")
	if err = run(context.Background(), in.verifyArgs(out)); err != nil {
		t.Fatal("verify depended on live deployment settings", err)
	}
	if _, err = os.Stat(filepath.Join(in.base, "unrelated-state")); !os.IsNotExist(err) {
		t.Fatal("verify inspected/created unrelated state")
	}
	unchanged(t, filepath.Join(out, "state.db"), beforeDB)
	unchanged(t, filepath.Join(out, "manifest.json"), beforeManifest)
	unchanged(t, out, beforeListing)
	if _, err = os.Stat(filepath.Join(out, "engine.lock")); !os.IsNotExist(err) {
		t.Fatal("verification created a lock")
	}
}

func TestStateBackupWrongKeyHeldLockAndMissingStateNeverCreateOutput(t *testing.T) {
	in, out := backupFixture(t)
	key, _ := secrets.Read(in.key, 32)
	wrong := filepath.Join(in.base, "secrets", "wrong.key")
	if err := secrets.Create(wrong, bytes.Repeat([]byte{0x5b}, 32)); err != nil {
		t.Fatal(err)
	}
	wrongOut := filepath.Join(in.base, "wrong-backup")
	args := in.backupArgs(wrongOut)
	for i := range args {
		if args[i] == in.key {
			args[i] = wrong
		}
	}
	mustFail(t, run(context.Background(), args), "wrong-key backup")
	if _, err := os.Stat(wrongOut); !os.IsNotExist(err) {
		t.Fatal("wrong key created output")
	}
	mustFail(t, run(context.Background(), []string{"state-verify", "--key-file", wrong, "--from", out}), "wrong-key verify")
	state, err := store.Open(context.Background(), in.data, key)
	if err != nil {
		t.Fatal(err)
	}
	lockedOut := filepath.Join(in.base, "locked-backup")
	mustFail(t, run(context.Background(), in.backupArgs(lockedOut)), "held-lock backup")
	state.Close()
	if _, err = os.Stat(lockedOut); !os.IsNotExist(err) {
		t.Fatal("held lock created output")
	}
	missing := filepath.Join(in.base, "missing-state")
	missingOut := filepath.Join(in.base, "missing-backup")
	args = in.backupArgs(missingOut)
	for i := range args {
		if args[i] == in.data {
			args[i] = missing
		}
	}
	mustFail(t, run(context.Background(), args), "missing-state backup")
	for _, path := range []string{missing, missingOut} {
		if _, err = os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("missing state was created", path)
		}
	}
}

func TestStateBackupOutputGuardsPreserveExistingTrees(t *testing.T) {
	in, existing := backupFixture(t)
	for _, target := range []string{existing, filepath.Join(in.data, "inside"), filepath.Join(filepath.Dir(in.key), "inside"), filepath.Join(in.dest, "inside"), filepath.Join(in.base, "filebridge"), filepath.Join(in.base, "missing-parent", "child")} {
		before := look(t, target)
		mustFail(t, run(context.Background(), in.backupArgs(target)), "unsafe output")
		unchanged(t, target, before)
	}
	alias := filepath.Join(in.base, "destination-alias")
	if err := os.Symlink(in.dest, alias); err == nil {
		target := filepath.Join(alias, "inside")
		mustFail(t, run(context.Background(), in.backupArgs(target)), "aliased destination output")
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatal("alias wrote into destination")
		}
	}
	// A current deployment root that is not in the saved binding is protected too.
	other := filepath.Join(in.base, "other-root")
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	args := append(in.backupArgs(filepath.Join(other, "backup")), "--root", "other="+other)
	mustFail(t, run(context.Background(), args), "configured root output")
}

func TestStateBackupManifestAndDatabaseTamperingRefusedWithoutChanges(t *testing.T) {
	in, out := backupFixture(t)
	manifestPath := filepath.Join(out, "manifest.json")
	dbPath := filepath.Join(out, "state.db")
	originalManifest, _ := os.ReadFile(manifestPath)
	originalDB, _ := os.ReadFile(dbPath)
	for _, change := range []string{"instance", "created", "counts", "mac", "new-format", "db"} {
		t.Run(change, func(t *testing.T) {
			if err := os.WriteFile(manifestPath, originalManifest, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dbPath, originalDB, 0600); err != nil {
				t.Fatal(err)
			}
			var manifest backupManifest
			_ = json.Unmarshal(originalManifest, &manifest)
			switch change {
			case "instance":
				manifest.InstanceID = strings.Repeat("b", 32)
			case "created":
				manifest.CreatedAt = manifest.CreatedAt.AddDate(0, 0, -1)
			case "counts":
				manifest.Counts["job"]++
			case "mac":
				manifest.MAC = strings.Repeat("0", 64)
			case "new-format":
				manifest.Format = 2
			case "db":
				data := append([]byte(nil), originalDB...)
				data[len(data)-1] ^= 1
				if err := os.WriteFile(dbPath, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if change != "db" {
				data, _ := json.Marshal(manifest)
				if err := os.WriteFile(manifestPath, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			beforeDB, beforeManifest, beforeDir := look(t, dbPath), look(t, manifestPath), look(t, out)
			mustFail(t, run(context.Background(), in.verifyArgs(out)), "tampered backup")
			unchanged(t, dbPath, beforeDB)
			unchanged(t, manifestPath, beforeManifest)
			unchanged(t, out, beforeDir)
		})
	}
}

func TestStateBackupVerifyRejectsIncompleteUnknownAndLinkedFiles(t *testing.T) {
	in, out := backupFixture(t)
	unknown := filepath.Join(out, "unexpected.txt")
	if err := os.WriteFile(unknown, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	before := look(t, unknown)
	mustFail(t, run(context.Background(), in.verifyArgs(out)), "unknown backup file")
	unchanged(t, unknown, before)
	if err := os.Remove(unknown); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(out, "state.db")
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		path := dbPath + suffix
		if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
			t.Fatal(err)
		}
		before := look(t, path)
		mustFail(t, run(context.Background(), in.verifyArgs(out)), "SQLite companion")
		unchanged(t, path, before)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(in.base, "backup-alias")
	if err := os.Symlink(out, alias); err == nil {
		mustFail(t, run(context.Background(), in.verifyArgs(alias)), "linked backup directory")
	}
	missing := filepath.Join(in.base, "missing-backup")
	mustFail(t, run(context.Background(), in.verifyArgs(missing)), "missing backup")
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("verify created a directory")
	}
}

func TestStateBackupMalformedSavedDestinationRefusesOutput(t *testing.T) {
	in, _ := backupFixture(t)
	key, _ := secrets.Read(in.key, 32)
	state, err := store.OpenExisting(context.Background(), in.data, key)
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(context.Background(), func(tx *store.Tx) error {
		row, err := tx.Get(context.Background(), "root_binding", "pilot")
		if err != nil {
			return err
		}
		next, _ := store.Encode(row.Kind, row.ID, map[string]any{"nested": map[string]string{"Path": in.dest}})
		next.State = row.State
		_, err = tx.Put(context.Background(), next, row.Version)
		return err
	})
	state.Close()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(in.base, "malformed-output")
	mustFail(t, run(context.Background(), in.backupArgs(out)), "malformed saved destination")
	if _, err = os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("malformed binding silently lost its guard")
	}
}

func TestStateBackupDetectableAncestorAlias(t *testing.T) {
	base := t.TempDir()
	protected := filepath.Join(base, "protected")
	alias := filepath.Join(base, "second-name")
	for _, path := range []string{protected, alias} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	identity, _ := os.Stat(protected)
	// Model a bind/subst name reporting the protected root's actual identity.
	stat := func(path string) (os.FileInfo, error) {
		if path == alias {
			return identity, nil
		}
		return os.Stat(path)
	}
	matched, err := backupHasAncestorIdentity(filepath.Join(alias, "new-backup"), identity, stat)
	if err != nil || !matched {
		t.Fatal("identical ancestor alias was missed", matched, err)
	}
	matched, err = backupHasAncestorIdentity(filepath.Join(alias, "new-backup"), identity, os.Stat)
	if err != nil || matched {
		t.Fatal("different directory was refused", matched, err)
	}
}

func TestStateBackupCanonicalManifestAndSnapshotPair(t *testing.T) {
	in, out := backupFixture(t)
	manifestPath := filepath.Join(out, "manifest.json")
	data, _ := os.ReadFile(manifestPath)
	var values map[string]any
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	reformatted, _ := json.MarshalIndent(values, "  ", "    ")
	if err := os.WriteFile(manifestPath, append(reformatted, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), in.verifyArgs(out)); err != nil {
		t.Fatal("JSON representation changed manifest meaning", err)
	}
	key, _ := secrets.Read(in.key, 32)
	state, err := store.OpenExisting(context.Background(), in.data, key)
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(context.Background(), func(tx *store.Tx) error {
		row, _ := store.Encode("fixture", "new-record", struct{}{})
		_, err := tx.Put(context.Background(), row, 0)
		return err
	})
	state.Close()
	if err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(in.base, "backup-two")
	if err = run(context.Background(), in.backupArgs(second)); err != nil {
		t.Fatal(err)
	}
	other, _ := os.ReadFile(filepath.Join(second, "state.db"))
	if err = os.WriteFile(filepath.Join(out, "state.db"), other, 0600); err != nil {
		t.Fatal(err)
	}
	mustFail(t, run(context.Background(), in.verifyArgs(out)), "snapshot from another genuine backup")
	mustFail(t, run(context.Background(), in.verifyArgs(in.data)), "live state as finished backup")
}

func TestStateBackupMissingOutputAndServeMissingDatabaseFailClosed(t *testing.T) {
	in := newInstall(t)
	key, _ := secrets.Read(in.key, 32)
	state, err := store.OpenExisting(context.Background(), in.data, key)
	if err != nil {
		t.Fatal(err)
	}
	args := in.backupArgs("")
	err = run(context.Background(), args)
	if err == nil || !strings.Contains(err.Error(), "--out") {
		t.Fatal("missing output inspected the held store", err)
	}
	state.Close()
	if err = os.Remove(filepath.Join(in.data, "state.db")); err != nil {
		t.Fatal(err)
	}
	value := options{data: in.data, key: in.key, admin: in.admin, zone: "UTC", listen: "127.0.0.1:0"}
	mustFail(t, serve(context.Background(), value), "serve without database")
	if _, err = os.Stat(filepath.Join(in.data, "state.db")); !os.IsNotExist(err) {
		t.Fatal("serve initialized empty replacement state")
	}
}
