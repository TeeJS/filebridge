package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRestoreInterlockAlwaysBlocksNormalOpensAndStagingIsRequestBound(t *testing.T) {
	if err := CheckRestoreInterlock(filepath.Join(t.TempDir(), ".RESTORE-STAGE-missing-marker")); err == nil {
		t.Fatal("case alias bypassed reserved staging name")
	}
	source, _, key := populated(t)
	parent := t.TempDir()
	stage := filepath.Join(parent, ".restore-stage-fixture")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Snapshot(context.Background(), filepath.Join(stage, "state.db")); err != nil {
		t.Fatal(err)
	}
	marker := []byte(`{"Format":1,"Kind":"filebridge-state-restore","Nonce":"owned-request"}`)
	for _, path := range []string{parent, stage} {
		if err := os.WriteFile(filepath.Join(path, RestorePendingFile), marker, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{parent, stage} {
		if state, err := Open(context.Background(), path, key); err == nil {
			state.Close()
			t.Fatal("normal Open bypassed interlock")
		}
		if state, err := OpenExisting(context.Background(), path, key); err == nil {
			state.Close()
			t.Fatal("existing Open bypassed interlock")
		}
	}
	if state, err := OpenRestoreStaging(context.Background(), stage, key, []byte("wrong-request")); err == nil {
		state.Close()
		t.Fatal("wrong restore request accepted")
	}
	state, err := OpenRestoreStaging(context.Background(), stage, key, marker)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := OpenRestoreStaging(context.Background(), stage, key, marker); err == nil {
		second.Close()
		t.Fatal("staging lock bypassed")
	}
	if err = state.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(stage, RestorePendingFile)); err != nil {
		t.Fatal(err)
	}
	if opened, err := OpenExisting(context.Background(), stage, key); err == nil {
		opened.Close()
		t.Fatal("lost marker made reserved staging executable")
	}
	if state, err := OpenRestoreStaging(context.Background(), stage, key, marker); err == nil {
		state.Close()
		t.Fatal("missing stage marker accepted")
	}
}

func TestVisitSnapshotIsReadOnlyAndPropagatesVisitorRefusal(t *testing.T) {
	file, key, expected := snapshot(t)
	before, beforeNames := stateOf(t, file), listing(t, filepath.Dir(file))
	visits := 0
	got, err := VisitSnapshot(context.Background(), file, key, func(row Record) error {
		if row.Version < 1 || row.CreatedAt.IsZero() || len(row.Payload) == 0 {
			t.Fatal("incomplete snapshot record")
		}
		visits++
		return nil
	})
	if err != nil || visits != expected.Records || got.SHA256 != expected.SHA256 {
		t.Fatal(visits, expected.Records, err)
	}
	wanted := errors.New("visitor refused the state")
	if _, err = VisitSnapshot(context.Background(), file, key, func(Record) error { return wanted }); !errors.Is(err, wanted) {
		t.Fatal("visitor error lost", err)
	}
	wrong := bytes.Clone(key)
	wrong[0] ^= 1
	visits = 0
	if _, err = VisitSnapshot(context.Background(), file, wrong, func(Record) error { visits++; return nil }); err == nil || visits != 0 {
		t.Fatal("wrong key exposed records")
	}
	if stateOf(t, file) != before || listing(t, filepath.Dir(file)) != beforeNames {
		t.Fatal("visitor changed snapshot")
	}
}

func TestInertBackupRejectsNormalOpenAndActivationRollsBack(t *testing.T) {
	source, _, key := populated(t)
	if err := source.Update(context.Background(), func(tx *Tx) error { return tx.ActivateRestoredSnapshot(context.Background()) }); err == nil {
		t.Fatal("activation accepted a live database")
	}
	parent := t.TempDir()
	stage := filepath.Join(parent, ".restore-stage-inert")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(stage, "state.db")
	info, err := source.BackupSnapshot(context.Background(), file)
	if err != nil || !info.InertBackup {
		t.Fatal("backup was not inert", err)
	}
	copyDir := t.TempDir()
	data, _ := os.ReadFile(file)
	if err = os.WriteFile(filepath.Join(copyDir, "state.db"), data, 0600); err != nil {
		t.Fatal(err)
	}
	before, beforeNames := stateOf(t, filepath.Join(copyDir, "state.db")), listing(t, copyDir)
	if copied, err := OpenExisting(context.Background(), copyDir, key); err == nil {
		copied.Close()
		t.Fatal("hand-copied backup became live")
	}
	if stateOf(t, filepath.Join(copyDir, "state.db")) != before || listing(t, copyDir) != beforeNames {
		t.Fatal("backup rejection wrote files")
	}
	marker := []byte("owned-restore-marker")
	for _, dir := range []string{parent, stage} {
		if err = os.WriteFile(filepath.Join(dir, RestorePendingFile), marker, 0600); err != nil {
			t.Fatal(err)
		}
	}
	staged, err := OpenRestoreStaging(context.Background(), stage, key, marker)
	if err != nil {
		t.Fatal(err)
	}
	refusal := errors.New("reset transaction failed")
	err = staged.Update(context.Background(), func(tx *Tx) error {
		if err := tx.ActivateRestoredSnapshot(context.Background()); err != nil {
			return err
		}
		return refusal
	})
	if !errors.Is(err, refusal) {
		t.Fatal(err)
	}
	var id int
	if err = staged.db.QueryRow("PRAGMA application_id").Scan(&id); err != nil || id != BackupApplicationID {
		t.Fatal("failed reset activated the backup", id, err)
	}
	if err = staged.Update(context.Background(), func(tx *Tx) error { return tx.ActivateRestoredSnapshot(context.Background()) }); err != nil {
		t.Fatal(err)
	}
	if err = staged.Close(); err != nil {
		t.Fatal(err)
	}
	activated, err := VerifySnapshot(context.Background(), file, key)
	if err != nil || activated.InertBackup {
		t.Fatal("committed activation did not persist", err)
	}
}
