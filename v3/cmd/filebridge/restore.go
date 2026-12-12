package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/secrets"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/gofrs/flock"
)

// Tests stop the operation at durable boundaries. No production caller sets it.
var restoreFault func(point, target string) error

func restoreCheckpoint(point, target string) error {
	if restoreFault != nil {
		return restoreFault(point, target)
	}
	return nil
}

func restoreState(ctx context.Context, value options) error {
	if value.backupFrom == "" || value.confirmRestore == "" {
		return errors.New("state-restore requires --from BACKUP and --confirm-restore INSTANCE_ID; the original engine must remain stopped")
	}
	if inside(value.data, value.admin) {
		return errors.New("state-restore requires --admin-token-file pointing to an existing private file outside the target state directory")
	}
	key, err := existingStateKey(value)
	if err != nil {
		return err
	}
	defer eraseBytes(key)
	token, err := secrets.Read(value.admin, 1024)
	if err != nil || len(strings.TrimSpace(string(token))) < 32 {
		return errors.New("restore requires an existing management-token file; it is never generated")
	}
	defer eraseBytes(token)
	manifest, _, err := verifyBackup(ctx, value.backupFrom, key)
	if err != nil {
		return err
	}
	if value.confirmRestore != manifest.InstanceID {
		return errors.New("confirm the installation ID shown by state-verify; restoring a second running copy is not supported")
	}
	target, err := restoreOutput(ctx, value, manifest, key)
	if err != nil {
		return err
	}
	if _, err = os.Lstat(target); errors.Is(err, os.ErrNotExist) {
		if err = os.Mkdir(target, 0700); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	root, err := os.OpenRoot(target)
	if err != nil {
		return err
	}
	defer root.Close()
	lock := flock.New(filepath.Join(target, "engine.lock"))
	locked, err := lock.TryLock()
	if err != nil || !locked {
		return errors.New("restore requires the exclusive target engine lock; existing files were preserved")
	}
	defer lock.Unlock()
	// Recheck after locking; only our newly created lock entry may be present.
	entries, err := os.ReadDir(target)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != "engine.lock" {
			return errors.New("restore target changed or is not empty; all existing files were preserved")
		}
	}
	marker, _ := json.Marshal(struct {
		Format                                int
		Kind, InstanceID, BackupSHA256, Nonce string
		At                                    time.Time
	}{1, "filebridge-state-restore", manifest.InstanceID, manifest.SHA256, model.ID(), time.Now().UTC()})
	markerInfo, err := createRestoreMarker(root, marker)
	if err != nil {
		return err
	}
	if err = restoreCheckpoint("marker", target); err != nil {
		return err
	}
	if err = checkRestoreTarget(root, target, markerInfo, marker); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(target, ".restore-stage-")
	if err != nil {
		return err
	}
	stageRoot, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	_, stageMarkerErr := createRestoreMarker(stageRoot, marker)
	stageRoot.Close()
	if stageMarkerErr != nil {
		return stageMarkerErr
	}
	if err = checkRestoreTarget(root, target, markerInfo, marker, filepath.Base(stage)); err != nil {
		return err
	}
	if err = copyRestoreDatabase(ctx, filepath.Join(value.backupFrom, "state.db"), filepath.Join(stage, "state.db"), manifest); err != nil {
		return err
	}
	if err = restoreCheckpoint("copied", target); err != nil {
		return err
	}
	staged, err := store.OpenRestoreStaging(ctx, stage, key, marker)
	if err != nil {
		return err
	}
	defer staged.Close()
	report, err := engine.PrepareRestoredState(ctx, staged, manifest.InstanceID, manifest.SHA256, manifest.CreatedAt)
	if err != nil {
		return err
	}
	if err = restoreCheckpoint("reset", target); err != nil {
		return err
	}
	snapshotName := "state.db.restoring"
	snapshot, err := staged.Snapshot(ctx, filepath.Join(target, snapshotName))
	if err != nil {
		return err
	}
	if snapshot.InertBackup || snapshot.InstanceID != manifest.InstanceID {
		return errors.New("reset snapshot identity did not match; partial state was preserved")
	}
	if err = staged.Close(); err != nil {
		return err
	}
	if err = restoreCheckpoint("snapshot", target); err != nil {
		return err
	}
	if err = checkRestoreTarget(root, target, markerInfo, marker, filepath.Base(stage)); err != nil {
		return err
	}
	// Both names are in the same local state directory. Hard-link publication is
	// exclusive on Linux/Windows; unsupported filesystems fail without a fallback.
	if err = os.Link(filepath.Join(target, snapshotName), filepath.Join(target, "state.db")); err != nil {
		return errors.New("state publication requires a new name and hard-link support; partial restore was preserved")
	}
	verified, err := store.VerifySnapshot(ctx, filepath.Join(target, "state.db"), key)
	if err != nil || verified.InertBackup || verified.SHA256 != snapshot.SHA256 || verified.InstanceID != manifest.InstanceID {
		return errors.New("published state failed verification; restore remains blocked for review")
	}
	limited := flushBackupDirectory(target) || snapshot.DirectoryFlushLimited
	if err = restoreCheckpoint("published", target); err != nil {
		return err
	}
	if err = checkRestoreTarget(root, target, markerInfo, marker, filepath.Base(stage)); err != nil {
		return err
	}
	alias, aliasErr := root.Lstat(snapshotName)
	final, finalErr := root.Lstat("state.db")
	if aliasErr != nil || finalErr != nil || !alias.Mode().IsRegular() || !final.Mode().IsRegular() || !os.SameFile(alias, final) {
		return errors.New("restore publication names changed; unknown files were preserved")
	}
	if err = root.Remove(snapshotName); err != nil {
		return err
	}
	if err = checkRestoreTarget(root, target, markerInfo, marker, filepath.Base(stage)); err != nil {
		return err
	}
	if err = root.Remove(store.RestorePendingFile); err != nil {
		return err
	}
	limited = flushBackupDirectory(target) || limited
	limited = flushBackupDirectory(filepath.Dir(target)) || limited
	fmt.Fprintf(os.Stdout, "Restored installation %s from %s: %d jobs, %d stale previews, %d interrupted runs, %d recovery reviews and %d revoked credentials.\n", report.InstanceID, manifest.CreatedAt.Format(time.RFC3339Nano), report.Jobs, report.Proposals, report.Runs, report.Intents, report.Credentials)
	fmt.Fprintln(os.Stdout, "Jobs are disabled and require approval; schedules remain paused. Review each job before re-enabling it, reissue agents and configure sign-in/notifications. Keep the original engine stopped.")
	fmt.Fprintln(os.Stdout, "Management access uses the supplied token file. If access was compromised, replace that file through your private secret procedure before starting.")
	fmt.Fprintf(os.Stdout, "Private staging %s is blocked from normal opens and may be removed after the restored installation is verified healthy. Keys, token files and browser profiles were not restored.\n", filepath.Base(stage))
	if limited {
		fmt.Fprintln(os.Stdout, "Directory flush is unsupported; power-loss persistence is limited. Keep the verified source backup.")
	}
	return nil
}

func restoreOutput(ctx context.Context, value options, manifest backupManifest, key []byte) (string, error) {
	if err := store.CheckRestoreInterlock(value.data); err != nil {
		return "", err
	}
	if info, err := os.Lstat(value.data); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("restore target must be a new or empty plain directory")
		}
		entries, err := os.ReadDir(value.data)
		if err != nil || len(entries) != 0 {
			return "", errors.New("restore refuses existing or partial state; preserve it and choose a new empty directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	target, err := canonicalBackupPath(value.data)
	if err != nil {
		return "", err
	}
	parent, err := os.Stat(filepath.Dir(target))
	if err != nil || !parent.IsDir() {
		return "", errors.New("restore target parent must already exist")
	}
	protected := []protectedStatePath{{"source backup", value.backupFrom}, {"key directory", filepath.Dir(value.key)}, {"management-token directory", filepath.Dir(value.admin)}}
	if value.workerToken != "" {
		protected = append(protected, protectedStatePath{"worker-token directory", filepath.Dir(value.workerToken)})
	}
	if value.workerSpool != "" {
		protected = append(protected, protectedStatePath{"spool", value.workerSpool})
	}
	roots, err := configuredRoots(value.roots, value.rootsJSON)
	if err != nil {
		return "", err
	}
	for _, root := range roots {
		protected = append(protected, protectedStatePath{"destination", root.Path})
	}
	info, err := store.VisitSnapshot(ctx, filepath.Join(value.backupFrom, "state.db"), key, func(row store.Record) error {
		if row.Kind != "root_binding" {
			return nil
		}
		path, err := engine.BackupDestinationPath(row)
		if err != nil {
			return err
		}
		protected = append(protected, protectedStatePath{"saved destination", path})
		return nil
	})
	if err != nil {
		return "", err
	}
	if info.SHA256 != manifest.SHA256 || info.InstanceID != manifest.InstanceID {
		return "", errors.New("verified source changed before restore; target was not created")
	}
	if err = checkStateOutputSeparation(target, protected); err != nil {
		return "", err
	}
	return target, nil
}

func createRestoreMarker(root *os.Root, data []byte) (os.FileInfo, error) {
	file, err := root.OpenFile(store.RestorePendingFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	_, writeErr := file.Write(data)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	info, statErr := file.Stat()
	closeErr := file.Close()
	if writeErr != nil || statErr != nil || closeErr != nil {
		return nil, errors.New("restore interlock could not be flushed; partial state was preserved")
	}
	return info, nil
}

func checkRestoreTarget(root *os.Root, target string, expected os.FileInfo, content []byte, stage ...string) error {
	held, err := root.Stat(".")
	current, currentErr := os.Stat(target)
	if err != nil || currentErr != nil || !os.SameFile(held, current) {
		return errors.New("restore target changed; all partial work was preserved")
	}
	allowed := map[string]bool{"engine.lock": true, store.RestorePendingFile: true, "state.db": true, "state.db.restoring": true}
	for _, name := range stage {
		allowed[name] = true
		info, err := root.Lstat(name)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("private restore staging changed; files were preserved")
		}
	}
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	entries, readErr := directory.ReadDir(-1)
	closeErr := directory.Close()
	if readErr != nil || closeErr != nil {
		return errors.New("restore target contents could not be checked")
	}
	for _, entry := range entries {
		if !allowed[entry.Name()] {
			return errors.New("unknown files appeared in the restore target; all files were preserved")
		}
	}
	before, err := root.Lstat(store.RestorePendingFile)
	if err != nil || !before.Mode().IsRegular() || !os.SameFile(expected, before) || before.Size() > 4096 {
		return errors.New("restore interlock changed; all partial work was preserved")
	}
	file, err := root.Open(store.RestorePendingFile)
	if err != nil {
		return err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(expected, opened) {
		return errors.New("restore interlock changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || !bytes.Equal(data, content) {
		return errors.New("restore interlock bytes changed; partial state was preserved")
	}
	after, err := root.Lstat(store.RestorePendingFile)
	if err != nil || !os.SameFile(expected, after) {
		return errors.New("restore interlock changed while reading")
	}
	return nil
}

type restoreContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r restoreContextReader) Read(value []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(value)
}

func copyRestoreDatabase(ctx context.Context, source, target string, manifest backupManifest) error {
	before, err := os.Lstat(source)
	if err != nil || !before.Mode().IsRegular() {
		return errors.New("restore source is no longer a plain snapshot")
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	opened, err := input.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return errors.New("restore source changed while opening")
	}
	output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, copyErr := io.CopyBuffer(io.MultiWriter(output, hash), io.LimitReader(restoreContextReader{ctx, input}, manifest.Bytes+1), make([]byte, 1<<20))
	if copyErr == nil {
		copyErr = output.Sync()
	}
	closeErr := output.Close()
	after, statErr := os.Lstat(source)
	if copyErr != nil || closeErr != nil || statErr != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) || n != manifest.Bytes || hex.EncodeToString(hash.Sum(nil)) != manifest.SHA256 {
		return errors.New("restore copy did not match the verified backup; partial staging was preserved")
	}
	return nil
}
