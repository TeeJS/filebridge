package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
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
)

type backupManifest struct {
	Format     int            `json:"format"`
	Kind       string         `json:"kind"`
	CreatedAt  time.Time      `json:"createdAt"`
	AppVersion string         `json:"appVersion"`
	Schema     int            `json:"schemaVersion"`
	InstanceID string         `json:"instanceId"`
	Bytes      int64          `json:"dbBytes"`
	SHA256     string         `json:"dbSha256"`
	Records    int            `json:"records"`
	Counts     map[string]int `json:"counts"`
	MAC        string         `json:"authentication"`
}

type protectedStatePath struct{ kind, path string }

// Verification has no live-state flags or defaults. An unrelated deployment
// environment must not make this read-only operation inspect an installation.
func parseBackupVerification(args []string) (options, error) {
	var value options
	flags := flag.NewFlagSet("state-verify", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.StringVar(&value.key, "key-file", env("FILEBRIDGE_KEY_FILE", ""), "Existing 32-byte state key")
	flags.StringVar(&value.backupFrom, "from", "", "Existing finished backup directory")
	if err := flags.Parse(args); err != nil {
		return value, err
	}
	if flags.NArg() != 0 || value.key == "" || value.backupFrom == "" {
		return value, errors.New("state-verify requires --from BACKUP_DIRECTORY and --key-file KEY")
	}
	var err error
	value.key, err = filepath.Abs(value.key)
	return value, err
}

func backupAuthentication(value backupManifest, key []byte) string {
	value.MAC = ""
	data, _ := json.Marshal(value)
	derivation := hmac.New(sha256.New, key)
	derivation.Write([]byte("FileBridge3-state-backup-mac-v1"))
	mac := hmac.New(sha256.New, derivation.Sum(nil))
	mac.Write([]byte("FileBridge3-state-backup-v1\x00"))
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

func existingStateKey(value options) ([]byte, error) {
	key, err := secrets.Read(value.key, 32)
	if err != nil || len(key) != 32 {
		return nil, errors.New("load the existing 32-byte state key; no key is generated")
	}
	return key, nil
}
func eraseBytes(value []byte) {
	for i := range value {
		value[i] = 0
	}
}

// Resolve the existing prefix without creating missing path components. This
// makes overlap checks account for parent-directory aliases and missing mounts.
func canonicalBackupPath(raw string) (string, error) {
	absolute, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	var suffix []string
	current := absolute
	for {
		if _, err = os.Lstat(current); err == nil {
			current, err = filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			for i := len(suffix) - 1; i >= 0; i-- {
				current = filepath.Join(current, suffix[i])
			}
			return current, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", errors.New("path has no accessible parent")
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
}

func backupOutput(ctx context.Context, value options, state *store.Store) (string, error) {
	if value.backupOut == "" {
		return "", errors.New("state-backup requires --out NEW_DIRECTORY")
	}
	target, err := canonicalBackupPath(value.backupOut)
	if err != nil {
		return "", err
	}
	base := strings.ToLower(filepath.Base(target))
	if base == "filebridge" || base == "filebridge-dev" || base == "file-bridge" {
		return "", errors.New("choose a separate backup directory, not a legacy installation name")
	}
	if _, err = os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("backup output must be a new directory; existing content is preserved")
	}
	parent, err := os.Stat(filepath.Dir(target))
	if err != nil || !parent.IsDir() {
		return "", errors.New("backup parent directory must already exist")
	}
	protected := []protectedStatePath{{"state", value.data}, {"key directory", filepath.Dir(value.key)}, {"management-token directory", filepath.Dir(value.admin)}}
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
	if state != nil {
		paths, err := engine.BackupDestinationPaths(ctx, state)
		if err != nil {
			return "", err
		}
		for _, path := range paths {
			protected = append(protected, protectedStatePath{"saved destination", path})
		}
	}
	if err := checkStateOutputSeparation(target, protected); err != nil {
		return "", err
	}
	return target, nil
}

func checkStateOutputSeparation(target string, protected []protectedStatePath) error {
	for _, protected := range protected {
		if protected.path == "" {
			continue
		}
		canonical, err := canonicalBackupPath(protected.path)
		if err != nil {
			return fmt.Errorf("the %s path could not be resolved; output was not created", protected.kind)
		}
		if inside(canonical, target) || inside(target, canonical) {
			return fmt.Errorf("state output must be separate from the %s", protected.kind)
		}
		if identity, err := os.Stat(canonical); err == nil {
			if !identity.IsDir() {
				return fmt.Errorf("the protected %s must be a directory", protected.kind)
			}
			aliases, err := backupHasAncestorIdentity(target, identity, os.Stat)
			if err != nil {
				return fmt.Errorf("the %s identity could not be checked", protected.kind)
			}
			if aliases {
				return fmt.Errorf("state output aliases the %s", protected.kind)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("the %s could not be checked", protected.kind)
		}
	}
	return nil
}

func backupHasAncestorIdentity(target string, identity os.FileInfo, stat func(string) (os.FileInfo, error)) (bool, error) {
	if info, err := stat(target); err == nil {
		if os.SameFile(identity, info) {
			return true, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	for ancestor := filepath.Dir(target); ; ancestor = filepath.Dir(ancestor) {
		info, err := stat(ancestor)
		if err != nil {
			return false, err
		}
		if os.SameFile(identity, info) {
			return true, nil
		}
		if filepath.Dir(ancestor) == ancestor {
			return false, nil
		}
	}
}

func backupState(ctx context.Context, value options) error {
	if _, err := backupOutput(ctx, value, nil); err != nil {
		return err
	}
	info, err := os.Lstat(filepath.Join(value.data, "state.db"))
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("state-backup requires an existing initialized 3.0 database; missing state is never created")
	}
	key, err := existingStateKey(value)
	if err != nil {
		return err
	}
	defer eraseBytes(key)
	state, err := store.OpenExisting(ctx, value.data, key)
	if err != nil {
		return fmt.Errorf("offline backup requires the existing key and exclusive engine lock: %w", err)
	}
	defer state.Close()
	row, err := state.Get(ctx, "settings", "main")
	if err != nil {
		return errors.New("installation settings are not initialized; no backup output was created")
	}
	identity, err := store.Decode[struct{ InstanceID string }](row)
	if err != nil || !opaqueInstallationID(identity.InstanceID) {
		return errors.New("installation identity could not be verified")
	}
	target, err := backupOutput(ctx, value, state)
	if err != nil {
		return err
	}
	if err = os.Mkdir(target, 0700); err != nil {
		return err
	}
	// Failures preserve the exclusively created partial directory for review. A
	// usable backup always has both files and passes state-verify.
	snapshot, err := state.BackupSnapshot(ctx, filepath.Join(target, "state.db"))
	if err != nil {
		return fmt.Errorf("backup incomplete; partial directory preserved: %w", err)
	}
	manifest := backupManifest{Format: 1, Kind: "filebridge-state-backup", CreatedAt: time.Now().UTC(), AppVersion: model.Version, Schema: snapshot.Schema, InstanceID: identity.InstanceID, Bytes: snapshot.Bytes, SHA256: snapshot.SHA256, Records: snapshot.Records, Counts: snapshot.ByKind}
	manifest.MAC = backupAuthentication(manifest, key)
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(target, "manifest.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("backup manifest could not be created; partial directory preserved: %w", err)
	}
	_, writeErr := file.Write(append(data, '\n'))
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		return errors.New("backup manifest could not be flushed; partial directory preserved")
	}
	limited := flushBackupDirectory(target) || snapshot.DirectoryFlushLimited
	limited = flushBackupDirectory(filepath.Dir(target)) || limited
	if _, _, err = verifyBackup(ctx, target, key); err != nil {
		return fmt.Errorf("backup read-back failed; files preserved: %w", err)
	}
	printBackupVerification(manifest)
	if limited {
		fmt.Fprintln(os.Stdout, "Directory flush is unsupported; power-loss persistence is limited. Keep another verified backup.")
	}
	return nil
}

func opaqueInstallationID(id string) bool {
	decoded, err := hex.DecodeString(id)
	return err == nil && len(decoded) == 16 && len(id) == 32
}

func flushBackupDirectory(path string) bool {
	directory, err := os.Open(path)
	if err != nil {
		return true
	}
	err = directory.Sync()
	closeErr := directory.Close()
	return err != nil || closeErr != nil
}

func readBackupManifest(path string) (backupManifest, error) {
	var value backupManifest
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() > 64<<10 {
		return value, errors.New("backup manifest must be a small plain file")
	}
	file, err := os.Open(path)
	if err != nil {
		return value, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return value, errors.New("backup manifest changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
	if err != nil || len(data) > 64<<10 {
		return value, errors.New("backup manifest could not be read")
	}
	after, err := os.Lstat(path)
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(opened, after) || !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		return value, errors.New("backup manifest changed while reading")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&value); err != nil || decoder.Decode(new(any)) != io.EOF {
		return value, errors.New("backup manifest is not supported JSON")
	}
	return value, nil
}

func verifyBackup(ctx context.Context, directory string, key []byte) (backupManifest, store.SnapshotInfo, error) {
	var zero backupManifest
	before, err := os.Lstat(directory)
	if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return zero, store.SnapshotInfo{}, errors.New("backup source must be an existing plain directory")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return zero, store.SnapshotInfo{}, err
	}
	if len(entries) != 2 {
		return zero, store.SnapshotInfo{}, errors.New("a finished backup contains only state.db and manifest.json")
	}
	for _, entry := range entries {
		if entry.Name() != "state.db" && entry.Name() != "manifest.json" {
			return zero, store.SnapshotInfo{}, errors.New("unexpected file in backup directory")
		}
	}
	manifest, err := readBackupManifest(filepath.Join(directory, "manifest.json"))
	if err != nil {
		return zero, store.SnapshotInfo{}, err
	}
	if manifest.Format != 1 || manifest.Kind != "filebridge-state-backup" || manifest.Schema != 1 || manifest.CreatedAt.IsZero() || !opaqueInstallationID(manifest.InstanceID) || manifest.Bytes < 1 || manifest.Records < 1 || len(manifest.Counts) > 512 {
		return zero, store.SnapshotInfo{}, errors.New("backup manifest format or schema is unsupported")
	}
	expectedMAC, err := hex.DecodeString(backupAuthentication(manifest, key))
	actualMAC, actualErr := hex.DecodeString(manifest.MAC)
	if err != nil || actualErr != nil || !hmac.Equal(expectedMAC, actualMAC) {
		return zero, store.SnapshotInfo{}, errors.New("backup authentication failed; key is incorrect or manifest changed")
	}
	verified, err := store.VerifySnapshot(ctx, filepath.Join(directory, "state.db"), key)
	if err != nil {
		return zero, store.SnapshotInfo{}, err
	}
	counts, _ := json.Marshal(verified.ByKind)
	expectedCounts, _ := json.Marshal(manifest.Counts)
	if !verified.InertBackup || verified.InstanceID != manifest.InstanceID || verified.Schema != manifest.Schema || verified.Bytes != manifest.Bytes || verified.SHA256 != manifest.SHA256 || verified.Records != manifest.Records || !bytes.Equal(counts, expectedCounts) {
		return zero, store.SnapshotInfo{}, errors.New("backup contents do not match the authenticated manifest")
	}
	after, err := os.Lstat(directory)
	if err != nil || !after.IsDir() || !os.SameFile(before, after) {
		return zero, store.SnapshotInfo{}, errors.New("backup directory changed while verifying")
	}
	again, err := os.ReadDir(directory)
	if err != nil || len(again) != 2 || again[0].Name() != "manifest.json" || again[1].Name() != "state.db" {
		return zero, store.SnapshotInfo{}, errors.New("backup directory contents changed while verifying")
	}
	return manifest, verified, nil
}

func printBackupVerification(manifest backupManifest) {
	fmt.Fprintf(os.Stdout, "Verified backup for installation %s, created %s by FileBridge %s (%d records, SHA-256 %s).\n", manifest.InstanceID, manifest.CreatedAt.Format(time.RFC3339Nano), manifest.AppVersion, manifest.Records, manifest.SHA256)
	fmt.Fprintln(os.Stdout, "Key and token files are not included. Keep them separately; this backup is unreadable without its key.")
}

func verifyStateBackup(ctx context.Context, value options) error {
	if value.backupFrom == "" {
		return errors.New("state-verify requires --from BACKUP_DIRECTORY")
	}
	key, err := existingStateKey(value)
	if err != nil {
		return err
	}
	defer eraseBytes(key)
	manifest, _, err := verifyBackup(ctx, value.backupFrom, key)
	if err != nil {
		return err
	}
	printBackupVerification(manifest)
	return nil
}
