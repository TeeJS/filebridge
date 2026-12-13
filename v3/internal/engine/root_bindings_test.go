package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

func restartRootEngine(t *testing.T, e *Engine) *Engine {
	t.Helper()
	options := e.Options
	options.ManagementToken = strings.Repeat("a", 64)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := New(context.Background(), e.State, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { next.Close() })
	return next
}
func TestUnenrolledDestinationIsReadOnlyAndExplicitEnrollmentIsIdempotent(t *testing.T) {
	e, p := testEngineEnrollment(t, false)
	ctx := context.Background()
	dest := e.Options.Roots[0].Path
	if _, _, err := e.Root("pilot"); err == nil {
		t.Fatal("unenrolled root was available")
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 0 {
		t.Fatal("serve wrote into an unenrolled root", err)
	}
	if _, err := e.EnrollRoot(ctx, p, "pilot", "other", false); err == nil {
		t.Fatal("confirmation mismatch accepted")
	}
	if _, err := e.EnrollRoot(ctx, p, "pilot", "pilot", false); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dest, rootMarkerName)
	before, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(name)
	if result, err := e.EnrollRoot(ctx, p, "pilot", "pilot", false); err != nil || result.Generation != 1 || !result.Resumed {
		t.Fatal("repeat enrollment changed authority", err)
	}
	after, _ := os.ReadFile(name)
	again, _ := os.Stat(name)
	if !bytes.Equal(before, after) || !info.ModTime().Equal(again.ModTime()) {
		t.Fatal("idempotent enrollment rewrote the marker")
	}
	if _, _, err := e.Root("pilot"); err != nil {
		t.Fatal(err)
	}
	config, err := e.Config(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(config)
	var marker rootMarker
	json.Unmarshal(before, &marker)
	if bytes.Contains(data, []byte(marker.MarkerID)) || bytes.Contains(data, []byte(e.roots["pilot"].binding.Hash)) {
		t.Fatal("root nonce/hash escaped through Config")
	}
}

func TestEnrollmentCrashPreservesUnknownBytesAndResumesExactPendingMarker(t *testing.T) {
	for _, point := range []string{"pending", "created", "partial", "verified"} {
		t.Run(point, func(t *testing.T) {
			e, p := testEngineEnrollment(t, false)
			ctx := context.Background()
			name := filepath.Join(e.Options.Roots[0].Path, rootMarkerName)
			e.rootEnrollmentFault = func(at string) error {
				if at == point {
					return errors.New("simulated stop")
				}
				return nil
			}
			if _, err := e.EnrollRoot(ctx, p, "pilot", "pilot", false); err == nil {
				t.Fatal("fault did not stop enrollment")
			}
			row, err := e.State.Get(ctx, rootBindingKind, "pilot")
			if err != nil || row.State != "pending" {
				t.Fatal("pending authority was not durable", err)
			}
			if _, _, err = e.Root("pilot"); err == nil {
				t.Fatal("pending enrollment allowed a write")
			}
			e.rootEnrollmentFault = nil
			if point == "created" || point == "partial" {
				before, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = e.EnrollRoot(ctx, p, "pilot", "pilot", false); err == nil {
					t.Fatal("torn marker was accepted")
				}
				after, _ := os.ReadFile(name)
				if !bytes.Equal(before, after) {
					t.Fatal("unknown partial marker was changed")
				}
				// Explicit test-operator preservation; the application never removes it.
				if err = os.Rename(name, name+".saved-test"); err != nil {
					t.Fatal(err)
				}
			}
			result, err := e.EnrollRoot(ctx, p, "pilot", "pilot", false)
			if err != nil || result.Generation != 1 || !result.Resumed {
				t.Fatal("exact pending enrollment did not resume", err)
			}
			if _, _, err = e.Root("pilot"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBlankMountpointAtStartupCannotBorrowAnOldEnrollment(t *testing.T) {
	e, p := testEngine(t)
	dest := e.Options.Roots[0].Path
	options := e.Options
	options.ManagementToken = strings.Repeat("a", 64)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dest, dest+"-mounted-tree"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	next, err := New(context.Background(), e.State, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { next.Close() })
	if _, _, err = next.Root("pilot"); err == nil {
		t.Fatal("empty mountpoint was accepted on restart")
	}
	if _, err = next.EnrollRoot(context.Background(), p, "pilot", "pilot", false); err == nil {
		t.Fatal("active binding silently rewrote a missing marker")
	}
	entries, _ := os.ReadDir(dest)
	if len(entries) != 0 {
		t.Fatal("unmounted directory received files")
	}
}

func TestMarkerFailureLatchesUntilRestartAndNeverRepairs(t *testing.T) {
	e, _ := testEngine(t)
	name := filepath.Join(e.Options.Roots[0].Path, rootMarkerName)
	data, _ := os.ReadFile(name)
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.Root("pilot"); err == nil {
		t.Fatal("missing marker was accepted")
	}
	if err := os.WriteFile(name, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.Root("pilot"); err == nil {
		t.Fatal("root failure did not latch")
	}
	next := restartRootEngine(t, e)
	if _, _, err := next.Root("pilot"); err != nil {
		t.Fatal("verified restored marker failed on restart", err)
	}
}

func TestChangedMarkersStayUntouchedOnStartup(t *testing.T) {
	for _, variant := range []string{"changed", "extra", "oversize", "directory", "symlink"} {
		t.Run(variant, func(t *testing.T) {
			e, _ := testEngine(t)
			dest := e.Options.Roots[0].Path
			name := filepath.Join(dest, rootMarkerName)
			original, _ := os.ReadFile(name)
			if err := os.Remove(name); err != nil {
				t.Fatal(err)
			}
			data := append([]byte(nil), original...)
			switch variant {
			case "changed":
				data[0] = 'x'
			case "extra":
				data = append(data, '\n')
			case "oversize":
				data = bytes.Repeat([]byte("x"), 513)
			case "directory":
				if err := os.Mkdir(name, 0700); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				target := filepath.Join(t.TempDir(), "marker")
				os.WriteFile(target, original, 0600)
				if err := os.Symlink(target, name); err != nil {
					t.Skip("symbolic links unavailable")
				}
			}
			if variant != "directory" && variant != "symlink" {
				if err := os.WriteFile(name, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			next := restartRootEngine(t, e)
			if _, _, err := next.Root("pilot"); err == nil {
				t.Fatal("changed marker was accepted")
			}
			if variant != "directory" && variant != "symlink" {
				after, _ := os.ReadFile(name)
				if !bytes.Equal(after, data) {
					t.Fatal("changed marker was repaired or deleted")
				}
			}
		})
	}
}

func restoreRootRecord(t *testing.T, e *Engine, old store.Record) {
	t.Helper()
	ctx := context.Background()
	if err := e.State.Update(ctx, func(tx *store.Tx) error {
		current, err := tx.Get(ctx, old.Kind, old.ID)
		if err != nil {
			return err
		}
		_, err = tx.Put(ctx, old, current.Version)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
func TestReenrollmentInvalidatesOldApprovalsAndQueueEvenWithoutEagerSweep(t *testing.T) {
	e, p, job, source := setupRun(t, true)
	ctx := context.Background()
	proposal, err := e.Preview(ctx, p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "root-pending-before"})
	if err != nil {
		t.Fatal(err)
	}
	oldProposal, _ := e.State.Get(ctx, "proposal", proposal.ID)
	run, err := e.RunJob(ctx, p, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "root-queued-before"})
	if err != nil {
		t.Fatal(err)
	}
	oldRun, _ := e.State.Get(ctx, "run", run.ID)
	name := filepath.Join(e.Options.Roots[0].Path, rootMarkerName)
	if _, err = e.EnrollRoot(ctx, p, "pilot", "pilot", true); err == nil {
		t.Fatal("reenrollment replaced a present marker")
	}
	if err = os.Remove(name); err != nil {
		t.Fatal(err)
	}
	result, err := e.EnrollRoot(ctx, p, "pilot", "pilot", true)
	if err != nil || result.Generation != 2 {
		t.Fatal("explicit missing-marker replacement failed", err)
	}
	row, _ := e.State.Get(ctx, "proposal", proposal.ID)
	stale, _ := store.Decode[proposalRecord](row)
	if stale.View.Status != "stale" || !stale.PlanDropped {
		t.Fatal("old proposal/plan was not invalidated")
	}
	if retried, err := e.Preview(ctx, p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "root-pending-before"}); err != nil || retried.Status != "stale" {
		t.Fatal("idempotent retry hid the stale enrollment", err)
	}
	finished, _ := e.GetRun(ctx, p, run.ID, 0, 50)
	if finished.State != "failed" {
		t.Fatal("old queued run remained live")
	}
	next := restartRootEngine(t, e)
	// Restore the old snapshots deliberately: safety must not depend on the sweep.
	restoreRootRecord(t, next, oldProposal)
	if _, err = next.DecideProposal(ctx, p, proposal.ID, true); err == nil {
		t.Fatal("old enrollment was approved")
	}
	if _, err = next.ApplyProposal(ctx, p, proposal.ID); err == nil {
		t.Fatal("old enrollment was applied")
	}
	for _, legacy := range []bool{false, true} {
		row := oldRun
		if legacy {
			record, _ := store.Decode[runRecord](row)
			record.RootBinding = transfer.RootBinding{}
			encoded, _ := store.Encode("run", row.ID, record)
			encoded.JobID = row.JobID
			encoded.State = "queued"
			row = encoded
		}
		restoreRootRecord(t, next, row)
		next.execute(ctx, run.ID)
		got, _ := next.GetRun(ctx, p, run.ID, 0, 50)
		if got.State != "failed" || source.opens != 0 {
			t.Fatal("stale/legacy queue opened the provider")
		}
	}
	if _, err = os.Stat(filepath.Join(next.Options.Roots[0].Path, "models/model.stl")); !os.IsNotExist(err) {
		t.Fatal("stale run published a file")
	}
}

func TestMissingMarkerRefusesWebPreviewBeforeBrowserTask(t *testing.T) {
	e, p, job, f, _ := setupWeb(t)
	if err := os.Remove(filepath.Join(e.Options.Roots[0].Path, rootMarkerName)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Preview(context.Background(), p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "missing-root-no-browser"}); err == nil {
		t.Fatal("preview with missing marker succeeded")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.tasks) != 0 {
		t.Fatal("unavailable root started a browser task")
	}
}

type publicationHookReader struct {
	reader io.Reader
	hook   func()
	fired  bool
}

func (r *publicationHookReader) Read(data []byte) (int, error) {
	n, err := r.reader.Read(data)
	if err == io.EOF && !r.fired {
		r.fired = true
		r.hook()
	}
	return n, err
}
func (r *publicationHookReader) Close() error { return nil }

func TestPublicationRechecksMarkerJobAndRevocationAfterStreaming(t *testing.T) {
	for _, change := range []string{"marker", "job", "credential"} {
		t.Run(change, func(t *testing.T) {
			e, owner, job, source := setupRun(t, true)
			ctx := context.Background()
			actor := owner
			filename := filepath.Join(e.Options.Roots[0].Path, "models/model.stl")
			if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filename, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			credentialID := ""
			if change == "credential" {
				credential, token, err := e.Auth.Create(ctx, "Publishing fixture", []string{"jobs:run", "runs:read"}, []string{job.ID}, nil)
				if err != nil {
					t.Fatal(err)
				}
				credentialID = credential.ID
				actor, err = e.Auth.Authenticate(ctx, "Bearer "+token)
				if err != nil {
					t.Fatal(err)
				}
			}
			run, err := e.RunJob(ctx, actor, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "publication-fence-" + change})
			if err != nil {
				t.Fatal(err)
			}
			source.open = func(context.Context) (io.ReadCloser, error) {
				return &publicationHookReader{reader: strings.NewReader("new"), hook: func() {
					var err error
					switch change {
					case "marker":
						err = os.Remove(filepath.Join(e.Options.Roots[0].Path, rootMarkerName))
					case "credential":
						err = e.Auth.Revoke(ctx, credentialID)
					case "job":
						err = e.State.Update(ctx, func(tx *store.Tx) error {
							row, err := tx.Get(ctx, "job", job.ID)
							if err != nil {
								return err
							}
							value, err := store.Decode[jobRecord](row)
							if err != nil {
								return err
							}
							value.View.Revision++
							next, err := store.Encode("job", row.ID, value)
							if err != nil {
								return err
							}
							next.State = row.State
							_, err = tx.Put(ctx, next, row.Version)
							return err
						})
					}
					if err != nil {
						t.Error(err)
					}
				}}, nil
			}
			e.execute(ctx, run.ID)
			result, err := e.GetRun(ctx, owner, run.ID, 0, 50)
			if err != nil || result.State != "failed" || result.Files != 0 {
				t.Fatal("publication fence did not stop the file", result, err)
			}
			data, _ := os.ReadFile(filename)
			if string(data) != "old" {
				t.Fatal("prior destination changed after publication was refused")
			}
		})
	}
}

func TestStartupRecoveryUsesEnrolledBindingAndPreservesForeignOrLegacyArtifacts(t *testing.T) {
	for _, mode := range []string{"same", "reenrolled", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			e, p, job, source := setupRun(t, true)
			ctx := context.Background()
			dest := e.Options.Roots[0].Path
			folder := filepath.Join(dest, "models")
			filename := filepath.Join(folder, "model.stl")
			os.MkdirAll(folder, 0700)
			os.WriteFile(filename, []byte("old"), 0600)
			run, err := e.RunJob(ctx, p, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "root-recovery-" + mode})
			if err != nil {
				t.Fatal(err)
			}
			_, writer, _ := e.Root("pilot")
			existing, err := transfer.Inspect(writer.Root, "models/model.stl")
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			size := int64(3)
			_, err = writer.Write(ctx, transfer.Spec{RunID: run.ID, RootID: "pilot", RelativePath: "models/model.stl", RootBinding: writer.RootBinding, Destination: existing, ExpectedBytes: &size, BeforePublish: func(context.Context) error {
				calls++
				if calls == 2 {
					return errors.New("simulated stop before publication")
				}
				return nil
			}}, strings.NewReader("new"))
			if !errors.Is(err, transfer.ErrPublishRefused) {
				t.Fatal("fixture did not preserve the interrupted replacement", err)
			}
			before := map[string][]byte{}
			entries, _ := os.ReadDir(folder)
			for _, entry := range entries {
				data, err := os.ReadFile(filepath.Join(folder, entry.Name()))
				if err != nil {
					t.Fatal(err)
				}
				before[entry.Name()] = data
			}
			if len(before) != 2 {
				t.Fatal("fixture did not retain stage and backup")
			}
			if err = e.State.Update(ctx, func(tx *store.Tx) error {
				row, err := tx.Get(ctx, "run", run.ID)
				if err != nil {
					return err
				}
				value, err := store.Decode[runRecord](row)
				if err != nil {
					return err
				}
				value.View.State = "running"
				next, err := store.Encode("run", row.ID, value)
				if err != nil {
					return err
				}
				next.JobID = row.JobID
				next.State = "running"
				_, err = tx.Put(ctx, next, row.Version)
				if err != nil {
					return err
				}
				if mode == "legacy" {
					rows, err := tx.Scan(ctx, store.Query{Kind: "intent", JobID: run.ID, Limit: 10})
					if err != nil {
						return err
					}
					for _, row := range rows.Items {
						intent, err := store.Decode[transfer.Intent](row)
						if err != nil {
							return err
						}
						intent.RootBinding = transfer.RootBinding{}
						next, err := store.Encode("intent", row.ID, intent)
						if err != nil {
							return err
						}
						next.JobID = row.JobID
						next.State = row.State
						if _, err = tx.Put(ctx, next, row.Version); err != nil {
							return err
						}
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if mode == "reenrolled" {
				if err = os.Remove(filepath.Join(dest, rootMarkerName)); err != nil {
					t.Fatal(err)
				}
				if _, err = e.EnrollRoot(ctx, p, "pilot", "pilot", true); err != nil {
					t.Fatal(err)
				}
			}
			next := restartRootEngine(t, e)
			if err = next.Start(ctx); err != nil {
				t.Fatal(err)
			}
			next.Stop()
			if source.opens != 0 {
				t.Fatal("restart re-downloaded interrupted work")
			}
			if _, _, err = next.Root("pilot"); err != nil {
				t.Fatal("a reviewed foreign intent blocked the new root", err)
			}
			review, err := next.Recoveries(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "same" {
				data, err := os.ReadFile(filename)
				if err != nil || string(data) != "old" || len(review) != 0 {
					t.Fatal("same-binding recovery did not restore only the prior bytes", err)
				}
			} else {
				after, _ := os.ReadDir(folder)
				if len(after) != len(before) || len(review) != 1 {
					t.Fatal("foreign recovery was executed or hidden")
				}
				for name, data := range before {
					actual, err := os.ReadFile(filepath.Join(folder, name))
					if err != nil || !bytes.Equal(actual, data) {
						t.Fatal("foreign recovery bytes changed", name, err)
					}
				}
			}
		})
	}
}

func TestNewDestinationsAreEnrolledOnceAndForeignMarkersAreLeftAlone(t *testing.T) {
	ctx := context.Background()
	e, p := testEngineEnrollment(t, false)
	done, failed := e.EnrollNewRoots(ctx, p)
	if len(failed) != 0 || len(done) != 1 || done[0].ID != "pilot" || done[0].Generation != 1 {
		t.Fatalf("new destination was not enrolled: %+v", done)
	}
	if again, _ := e.EnrollNewRoots(ctx, p); len(again) != 0 {
		t.Fatalf("an enrolled destination was enrolled again: %+v", again)
	}
	if _, _, _, err := e.rootWithBinding("pilot", nil); err != nil {
		t.Fatalf("enrolled destination is not usable: %v", err)
	}

	other, q := testEngineEnrollment(t, false)
	other.mu.Lock()
	path := other.roots["pilot"].view.Path
	other.mu.Unlock()
	if err := os.WriteFile(filepath.Join(path, rootMarkerName), []byte("someone else's marker"), 0600); err != nil {
		t.Fatal(err)
	}
	if done, failed := other.EnrollNewRoots(ctx, q); len(done) != 0 || len(failed) != 0 {
		t.Fatalf("a folder with a foreign marker was enrolled: %+v", done)
	}
}
