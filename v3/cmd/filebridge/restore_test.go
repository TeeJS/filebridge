package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/secrets"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

type restoreDriveFixture struct{ opens int }

func (*restoreDriveFixture) Metadata(context.Context, string, string) (drive.File, error) {
	return drive.File{ID: "root", Name: "Fixture folder", MIME: drive.FolderMIME}, nil
}
func (*restoreDriveFixture) Children(context.Context, string, string) ([]drive.File, error) {
	sum := md5.Sum([]byte("new"))
	return []drive.File{{ID: "one", Name: "model.stl", Size: "3", MD5: hex.EncodeToString(sum[:]), MIME: "application/octet-stream"}}, nil
}
func (s *restoreDriveFixture) Open(context.Context, drive.File) (io.ReadCloser, error) {
	s.opens++
	return io.NopCloser(strings.NewReader("new")), nil
}

type restoreInstall struct {
	install
	backup          string
	manifest        backupManifest
	agent, job, run string
}

func restorableBackup(t *testing.T) restoreInstall {
	t.Helper()
	in := newInstall(t)
	if err := in.enroll(t); err != nil {
		t.Fatal(err)
	}
	key, _ := secrets.Read(in.key, 32)
	token, _ := secrets.Read(in.admin, 1024)
	state, err := store.OpenExisting(context.Background(), in.data, key)
	if err != nil {
		t.Fatal(err)
	}
	source := &restoreDriveFixture{}
	e, err := engine.New(context.Background(), state, engine.Options{DataDirectory: in.data, ManagementToken: strings.TrimSpace(string(token)), TimeZone: "UTC", Roots: []model.Root{{ID: "pilot", Path: in.dest}}, DriveSource: source})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := e.Auth.Authenticate(context.Background(), "Bearer "+strings.TrimSpace(string(token)))
	if err != nil {
		t.Fatal(err)
	}
	job, err := e.SaveJob(context.Background(), owner, "", 0, model.JobDraft{Name: "Restore fixture", Provider: "drive", SourceURL: "https://drive.google.com/drive/folders/fixture123", DestinationRootID: "pilot", RelativeDestination: "models", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := e.Preview(context.Background(), owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "before-backup-queued"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.DecideProposal(context.Background(), owner, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	run, err := e.ApplyProposal(context.Background(), owner, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Preview(context.Background(), owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "before-backup-pending"}); err != nil {
		t.Fatal(err)
	}
	_, agent, err := e.Auth.Create(context.Background(), "Old agent", []string{"jobs:read"}, []string{job.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	if err = state.Close(); err != nil {
		t.Fatal(err)
	}
	if source.opens != 0 {
		t.Fatal("fixture unexpectedly transferred")
	}
	backup := filepath.Join(in.base, "restore-backup")
	if err = runCommandForRestoreFixture(in, backup); err != nil {
		t.Fatal(err)
	}
	manifest, _, err := verifyBackup(context.Background(), backup, key)
	if err != nil {
		t.Fatal(err)
	}
	return restoreInstall{in, backup, manifest, agent, job.ID, run.ID}
}

func runCommandForRestoreFixture(in install, out string) error {
	return run(context.Background(), in.backupArgs(out))
}
func (in restoreInstall) args(target string) []string {
	return []string{"state-restore", "--data-dir", target, "--key-file", in.key, "--admin-token-file", in.admin, "--from", in.backup, "--confirm-restore", in.manifest.InstanceID}
}

func restoreTree(t *testing.T, root string) map[string]entry {
	t.Helper()
	out := map[string]entry{}
	if err := filepath.WalkDir(root, func(path string, info os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(root, path)
		out[relative] = look(t, path)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}
func unchangedRestoreTree(t *testing.T, root string, before map[string]entry) {
	t.Helper()
	after := restoreTree(t, root)
	if len(after) != len(before) {
		t.Fatal("partial restore file count changed")
	}
	for path, value := range before {
		unchanged(t, filepath.Join(root, path), value)
	}
}

func TestStateRestoreCreatesPausedRevokedInstallationAndPreservesSource(t *testing.T) {
	in := restorableBackup(t)
	target := filepath.Join(in.base, "restored-state3")
	beforeDB := look(t, filepath.Join(in.backup, "state.db"))
	beforeManifest := look(t, filepath.Join(in.backup, "manifest.json"))
	beforeOriginal := look(t, filepath.Join(in.data, "state.db"))
	beforeMarker := look(t, filepath.Join(in.dest, rootMarker))
	if err := run(context.Background(), in.args(target)); err != nil {
		t.Fatal(err)
	}
	unchanged(t, filepath.Join(in.backup, "state.db"), beforeDB)
	unchanged(t, filepath.Join(in.backup, "manifest.json"), beforeManifest)
	unchanged(t, filepath.Join(in.data, "state.db"), beforeOriginal)
	unchanged(t, filepath.Join(in.dest, rootMarker), beforeMarker)
	for _, name := range []string{store.RestorePendingFile, "state.db.restoring"} {
		if _, err := os.Lstat(filepath.Join(target, name)); !os.IsNotExist(err) {
			t.Fatal("completion interlock/alias remained", name)
		}
	}
	key, _ := secrets.Read(in.key, 32)
	token, _ := secrets.Read(in.admin, 1024)
	state, err := store.OpenExisting(context.Background(), target, key)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	e, err := engine.New(context.Background(), state, engine.Options{DataDirectory: target, ManagementToken: strings.TrimSpace(string(token)), Roots: []model.Root{{ID: "pilot", Path: in.dest}}})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	owner, err := e.Auth.Authenticate(context.Background(), "Bearer "+strings.TrimSpace(string(token)))
	if err != nil {
		t.Fatal(err)
	}
	config, err := e.Config(context.Background(), owner)
	if err != nil || !config.SchedulesPaused || config.InstanceID != in.manifest.InstanceID || len(config.Roots) != 1 || !config.Roots[0].Available {
		t.Fatal("restored configuration was not safe/usable", err)
	}
	if _, err = e.Auth.Authenticate(context.Background(), "Bearer "+in.agent); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatal("past agent revived", err)
	}
	job, err := e.GetJob(context.Background(), owner, in.job)
	if err != nil || job.Enabled || job.Authority != "approval" {
		t.Fatal("standing job authority revived", err)
	}
	runRow, _ := state.Get(context.Background(), "run", in.run)
	if runRow.State != "interrupted" {
		t.Fatal("queued run revived")
	}
	stages, err := filepath.Glob(filepath.Join(target, ".restore-stage-*"))
	if err != nil || len(stages) != 1 {
		t.Fatal("private staging missing", stages, err)
	}
	if stage, err := store.OpenExisting(context.Background(), stages[0], key); err == nil {
		stage.Close()
		t.Fatal("retained staging could start as an engine")
	}
	// Even a lost marker cannot turn the reserved staging name into a live installation.
	if err = os.Remove(filepath.Join(stages[0], store.RestorePendingFile)); err != nil {
		t.Fatal(err)
	}
	if stage, err := store.OpenExisting(context.Background(), stages[0], key); err == nil {
		stage.Close()
		t.Fatal("reserved staging name was accepted without marker")
	}
}

func TestStateRestoreFailureBoundariesStayBlockedAndRefuseResume(t *testing.T) {
	in := restorableBackup(t)
	key, _ := secrets.Read(in.key, 32)
	for _, point := range []string{"marker", "copied", "reset", "snapshot", "published"} {
		t.Run(point, func(t *testing.T) {
			target := filepath.Join(in.base, "failed-"+point)
			restoreFault = func(current, _ string) error {
				if current == point {
					return errors.New("injected stop")
				}
				return nil
			}
			t.Cleanup(func() { restoreFault = nil })
			mustFail(t, run(context.Background(), in.args(target)), "interrupted restore")
			restoreFault = nil
			if _, err := os.Stat(filepath.Join(target, store.RestorePendingFile)); err != nil {
				t.Fatal("interrupted restore lost its interlock", err)
			}
			if opened, err := store.OpenExisting(context.Background(), target, key); err == nil {
				opened.Close()
				t.Fatal("normal state open bypassed restore")
			}
			before := restoreTree(t, target)
			mustFail(t, run(context.Background(), in.args(target)), "automatic restore resume")
			unchangedRestoreTree(t, target, before)
		})
	}
}

func TestStateRestoreWrongInputsCreateNothing(t *testing.T) {
	in := restorableBackup(t)
	for _, which := range []string{"confirmation", "wrong-key", "missing-key", "missing-admin", "tamper"} {
		t.Run(which, func(t *testing.T) {
			target := filepath.Join(in.base, "invalid-"+which)
			args := in.args(target)
			switch which {
			case "confirmation":
				args[len(args)-1] = strings.Repeat("b", 32)
			case "wrong-key":
				path := filepath.Join(in.base, "secrets", "wrong.key")
				if err := secrets.Create(path, make([]byte, 32)); err != nil {
					t.Fatal(err)
				}
				for i := range args {
					if args[i] == in.key {
						args[i] = path
					}
				}
			case "missing-key":
				for i := range args {
					if args[i] == in.key {
						args[i] = filepath.Join(in.base, "secrets", "absent.key")
					}
				}
			case "missing-admin":
				for i := range args {
					if args[i] == in.admin {
						args[i] = filepath.Join(in.base, "secrets", "absent.token")
					}
				}
			case "tamper":
				file := filepath.Join(in.backup, "manifest.json")
				original, _ := os.ReadFile(file)
				if err := os.WriteFile(file, []byte(`{"format":2}`), 0600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.WriteFile(file, original, 0600) })
			}
			mustFail(t, run(context.Background(), args), "unverified restore")
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatal("invalid input created target")
			}
		})
	}
}

func TestStateRestoreRefusesExistingPartialAndProtectedTargets(t *testing.T) {
	in := restorableBackup(t)
	for _, name := range []string{"state.db", "state.db-wal", "state.db-shm", "restore.pending", "unrelated.txt", "jobs.json"} {
		target := filepath.Join(in.base, "existing-"+strings.ReplaceAll(name, ".", "-"))
		if err := os.Mkdir(target, 0700); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(target, name)
		if err := os.WriteFile(file, []byte("preserve-exactly"), 0600); err != nil {
			t.Fatal(err)
		}
		before := restoreTree(t, target)
		mustFail(t, run(context.Background(), in.args(target)), "existing restore target")
		unchangedRestoreTree(t, target, before)
	}
	for _, target := range []string{filepath.Join(in.dest, "new-state"), filepath.Join(filepath.Dir(in.key), "new-state"), filepath.Join(in.backup, "new-state"), filepath.Join(in.base, ".restore-stage-wrong-target")} {
		mustFail(t, run(context.Background(), in.args(target)), "protected restore target")
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatal("protected target was created", target)
		}
	}
}

func TestStateRestoreNeverOverwritesForeignPublicationOrMarker(t *testing.T) {
	in := restorableBackup(t)
	for _, which := range []string{"publication", "marker"} {
		t.Run(which, func(t *testing.T) {
			target := filepath.Join(in.base, "foreign-"+which)
			foreign := filepath.Join(target, "state.db")
			if which == "marker" {
				foreign = filepath.Join(target, store.RestorePendingFile)
			}
			restoreFault = func(point, _ string) error {
				if point == "snapshot" {
					return os.WriteFile(foreign, []byte("foreign-bytes-preserve"), 0600)
				}
				return nil
			}
			t.Cleanup(func() { restoreFault = nil })
			mustFail(t, run(context.Background(), in.args(target)), "foreign output replacement")
			restoreFault = nil
			value, err := os.ReadFile(foreign)
			if err != nil || string(value) != "foreign-bytes-preserve" {
				t.Fatal("foreign output changed", err)
			}
		})
	}
}

func TestStateRestoreEmptyExistingDirectoryAndRestoreAudit(t *testing.T) {
	in := restorableBackup(t)
	target := filepath.Join(in.base, "empty-target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), in.args(target)); err != nil {
		t.Fatal("empty target refused", err)
	}
	key, _ := secrets.Read(in.key, 32)
	info, err := store.VerifySnapshot(context.Background(), filepath.Join(target, "state.db"), key)
	if err != nil || info.InstanceID != in.manifest.InstanceID {
		t.Fatal(info.InstanceID, err)
	}
	if info.ByKind["restore_audit"] != 1 {
		t.Fatal("restore audit missing")
	}
	// The source remains a separately authenticated immutable backup.
	if err = run(context.Background(), in.verifyArgs(in.backup)); err != nil {
		t.Fatal(err)
	}
}

func TestStateRestoreUnknownFilesAndAuthenticatedIdentityMismatchRefuse(t *testing.T) {
	in := restorableBackup(t)
	target := filepath.Join(in.base, "foreign-extra")
	restoreFault = func(point, _ string) error {
		if point == "snapshot" {
			return os.WriteFile(filepath.Join(target, "user-file.txt"), []byte("preserve"), 0600)
		}
		return nil
	}
	t.Cleanup(func() { restoreFault = nil })
	mustFail(t, run(context.Background(), in.args(target)), "unknown file during restore")
	restoreFault = nil
	if value, err := os.ReadFile(filepath.Join(target, "user-file.txt")); err != nil || string(value) != "preserve" {
		t.Fatal("unknown file changed", err)
	}
	key, _ := secrets.Read(in.key, 32)
	manifest := in.manifest
	manifest.InstanceID = strings.Repeat("b", 32)
	manifest.MAC = backupAuthentication(manifest, key)
	data, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(in.backup, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(in.base, "identity-mismatch")
	args := in.args(other)
	args[len(args)-1] = manifest.InstanceID
	mustFail(t, run(context.Background(), args), "authenticated manifest with wrong state identity")
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatal("identity mismatch wrote target")
	}
}

func TestStateRestoreInterlockBlocksInitBeforeSecretCreation(t *testing.T) {
	for _, staging := range []bool{false, true} {
		base := t.TempDir()
		name := "partial-state3"
		if staging {
			name = ".restore-stage-fixture"
		}
		data := filepath.Join(base, name)
		if err := os.Mkdir(data, 0700); err != nil {
			t.Fatal(err)
		}
		if !staging {
			if err := os.WriteFile(filepath.Join(data, store.RestorePendingFile), []byte("unknown-preserve"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		value := options{data: data, key: filepath.Join(base, "secrets", "absent.key"), admin: filepath.Join(base, "secrets", "absent.token")}
		mustFail(t, initialize(context.Background(), value), "init over partial restore")
		for _, path := range []string{value.key, value.admin, filepath.Join(data, "state.db")} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("blocked init created state or a secret", path)
			}
		}
	}
}

func TestHandCopiedBackupCannotBeServedOrInitialized(t *testing.T) {
	in := restorableBackup(t)
	copyDir := filepath.Join(in.base, "hand-copy-state3")
	if err := os.Mkdir(copyDir, 0700); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(in.backup, "state.db"))
	if err := os.WriteFile(filepath.Join(copyDir, "state.db"), data, 0600); err != nil {
		t.Fatal(err)
	}
	before := restoreTree(t, copyDir)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := serve(ctx, options{data: copyDir, key: in.key, admin: in.admin, listen: "127.0.0.1:0", zone: "UTC"})
	if err == nil || !strings.Contains(err.Error(), "state-restore") {
		t.Fatal("copied backup was not refused as inert", err)
	}
	unchangedRestoreTree(t, copyDir, before)
}

func TestStateRestoreRequiresTokenOutsideTarget(t *testing.T) {
	in := restorableBackup(t)
	target := filepath.Join(in.base, "token-inside")
	args := in.args(target)
	for i := range args {
		if args[i] == in.admin {
			args[i] = filepath.Join(target, "admin.token")
		}
	}
	err := run(context.Background(), args)
	if err == nil || !strings.Contains(err.Error(), "outside the target") {
		t.Fatal("missing external token guidance", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("token guidance created target")
	}
}
