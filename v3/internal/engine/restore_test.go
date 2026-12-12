package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
	"golang.org/x/oauth2"
)

func restoreFixtureRow(t *testing.T, state *store.Store, kind, id, job, status string, value any) {
	t.Helper()
	err := state.Update(context.Background(), func(tx *store.Tx) error {
		old, err := tx.Get(context.Background(), kind, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		next, err := store.Encode(kind, id, value)
		if err != nil {
			return err
		}
		next.JobID, next.State = job, status
		_, err = tx.Put(context.Background(), next, old.Version)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Semantic reset fixtures already own an open temporary store. Model the inert
// archive header without exposing a key or adding a production stamping API.
func stampRestoreEngineFixture(t *testing.T, e *Engine) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(e.Options.DataDirectory, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(fmt.Sprintf("PRAGMA application_id=%d; PRAGMA user_version=%d", store.BackupApplicationID, store.BackupApplicationID))
	closeErr := db.Close()
	if err != nil || closeErr != nil {
		t.Fatal("fixture archive stamp", err, closeErr)
	}
}

func TestPrepareRestoredStateRevokesPastAuthorityAndNeverTouchesDestination(t *testing.T) {
	e, p, job, source := setupRun(t, false)
	ctx := context.Background()
	draft := job.JobDraft
	draft.Schedule = model.Schedule{Kind: "interval", EveryMinutes: 1, TimeZone: "UTC", MissedPolicy: "once"}
	job, err := e.SaveJob(ctx, p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	setScheduleAnchor(t, e, job.ID, time.Now().Add(-24*time.Hour))
	proposal, err := e.Preview(ctx, p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "restore-approved"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.DecideProposal(ctx, p, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	run, err := e.ApplyProposal(ctx, p, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := e.Preview(ctx, p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "restore-pending"})
	if err != nil {
		t.Fatal(err)
	}
	approved, err := e.Preview(ctx, p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "restore-awaiting-apply"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.DecideProposal(ctx, p, approved.ID, true); err != nil {
		t.Fatal(err)
	}
	_, agentToken, err := e.Auth.Create(ctx, "Restored old agent", []string{"jobs:read", "jobs:run"}, []string{job.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	root, _, err := e.Root("pilot")
	if err != nil {
		t.Fatal(err)
	}
	if err = root.MkdirAll("models", 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"models/model.stl": "current-live-bytes", "models/.filebridge3-old.part": "past-stage", "models/.filebridge3-old.backup": "past-backup"}
	for path, content := range files {
		if err = root.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	_, _, binding, _ := e.rootWithBinding("pilot", nil)
	rootBefore, _ := e.State.Get(ctx, rootBindingKind, "pilot")
	settingsBefore, _ := e.settings(ctx)
	restoreFixtureRow(t, e.State, "run", "other-running", job.ID, "running", runRecord{View: model.Run{ID: "other-running", JobID: job.ID, State: "running"}})
	restoreFixtureRow(t, e.State, "run", "past-success", job.ID, "succeeded", runRecord{View: model.Run{ID: "past-success", JobID: job.ID, State: "succeeded"}})
	restoreFixtureRow(t, e.State, "intent", "old", run.ID, "prepared", transfer.Intent{ID: "old", RunID: run.ID, RootID: "pilot", RelativePath: "models/model.stl", State: "prepared", RootBinding: binding})
	restoreFixtureRow(t, e.State, "schedule_claim", "claim", job.ID, "pending", scheduleClaim{JobID: job.ID, Revision: job.Revision, CreatedAt: time.Now(), RetryAt: time.Now()})
	restoreFixtureRow(t, e.State, "schedule_cursor", job.ID, job.ID, "", scheduleCursor{Revision: job.Revision, Cursor: time.Now().Add(-24 * time.Hour)})
	restoreFixtureRow(t, e.State, "oauth_state", "past-link", "", "pending", map[string]string{"secret": "old-browser-binding"})
	restoreFixtureRow(t, e.State, "web_login", "past-web", "", "active", map[string]string{"secret": "old-lease"})
	restoreFixtureRow(t, e.State, "account", "google", "", "connected", googleAccount{View: model.Account{ID: "google", Provider: "drive", State: "connected"}, Token: &oauth2.Token{AccessToken: "old-provider-access", RefreshToken: "old-provider-refresh"}, ClientID: "old-client", IdentityID: "old-identity"})
	restoreFixtureRow(t, e.State, "account", "site", "", "connected", struct{ View model.Account }{model.Account{ID: "site", Provider: "web", State: "connected"}})
	restoreFixtureRow(t, e.State, "google_config", "main", "", "", googleSettings{ClientID: "old-client", ClientSecret: "old-client-secret", RedirectURL: "https://filebridge.example/api/v1/oauth/google/callback"})
	saveTestWebhook(t, e, p, "https://example.com/past-hook")
	putTestAlert(t, e, "past-alert")
	restoreFixtureRow(t, e.State, "web_seen", "seen", job.ID, "seen", map[string]string{"item": "completed-before-backup"})
	seenBefore, _ := e.State.Get(ctx, "web_seen", "seen")
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	stampRestoreEngineFixture(t, e)
	report, err := PrepareRestoredState(ctx, e.State, e.InstanceID, strings.Repeat("d", 64), time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if report.Jobs != 1 || report.Runs != 2 || report.Proposals != 2 || report.Credentials != 1 || report.Intents != 1 || report.Accounts != 2 {
		t.Fatal(report)
	}
	settingsAfter, _ := e.settings(ctx)
	if !settingsAfter.SchedulesPaused || settingsAfter.WebhookURL != "" || settingsAfter.SchedulerSecret != settingsBefore.SchedulerSecret || settingsAfter.InstanceID != settingsBefore.InstanceID {
		t.Fatal("identity or restored pause settings wrong")
	}
	for _, id := range []string{pending.ID, approved.ID} {
		row, _ := e.State.Get(ctx, "proposal", id)
		value, _ := store.Decode[proposalRecord](row)
		if row.State != "stale" || !value.PlanDropped {
			t.Fatal("proposal survived restore", id)
		}
		if _, err = e.State.Get(ctx, planKind, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("pending plan survived", id, err)
		}
	}
	for _, id := range []string{run.ID, "other-running"} {
		row, _ := e.State.Get(ctx, "run", id)
		if row.State != "interrupted" {
			t.Fatal("run remained executable", id)
		}
	}
	oldSuccess, _ := e.State.Get(ctx, "run", "past-success")
	if oldSuccess.State != "succeeded" {
		t.Fatal("history erased")
	}
	for _, kind := range []string{"schedule_cursor", "oauth_state", "web_login", notificationKind} {
		rows, _ := e.State.Scan(ctx, store.Query{Kind: kind})
		if rows.Total != 0 {
			t.Fatal("private authority survived", kind)
		}
	}
	claim, _ := e.State.Get(ctx, "schedule_claim", "claim")
	if claim.State != "cancelled" {
		t.Fatal("claim remained pending")
	}
	intents, err := e.State.Pending(ctx)
	if err != nil || len(intents) != 0 {
		t.Fatal("restored recovery remained automatic", intents, err)
	}
	intent, _ := e.State.Get(ctx, "intent", "old")
	if intent.State != "needs_review" {
		t.Fatal("intent hidden from review")
	}
	googleRow, _ := e.State.Get(ctx, "account", "google")
	google, _ := store.Decode[googleAccount](googleRow)
	if google.Token != nil || google.View.State != "needs_login" || google.IdentityID != "old-identity" {
		t.Fatal("Google token resurrected or identity lost")
	}
	configRow, _ := e.State.Get(ctx, "google_config", "main")
	config, _ := store.Decode[googleSettings](configRow)
	if config.ClientSecret != "" {
		t.Fatal("old client secret resurrected")
	}
	rootAfter, _ := e.State.Get(ctx, rootBindingKind, "pilot")
	seenAfter, _ := e.State.Get(ctx, "web_seen", "seen")
	if !bytes.Equal(rootBefore.Payload, rootAfter.Payload) || !bytes.Equal(seenBefore.Payload, seenAfter.Payload) {
		t.Fatal("root or seen history changed")
	}
	options := e.Options
	options.ManagementToken = strings.Repeat("a", 64)
	resumed, err := New(ctx, e.State, options)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if _, err = resumed.Auth.Authenticate(ctx, "Bearer "+agentToken); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatal("old agent token resurrected", err)
	}
	owner, err := resumed.Auth.Authenticate(ctx, "Bearer "+options.ManagementToken)
	if err != nil {
		t.Fatal("current owner file lost authority", err)
	}
	if err = resumed.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err = resumed.claimDue(ctx, time.Now().Add(7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	resumed.Stop()
	if source.opens != 0 {
		t.Fatal("restore started a transfer")
	}
	for path, want := range files {
		got, err := os.ReadFile(filepath.Join(e.Options.Roots[0].Path, filepath.FromSlash(path)))
		if err != nil || string(got) != want {
			t.Fatal("recovery changed destination", path, err)
		}
	}
	if _, err = resumed.ApplyProposal(ctx, owner, pending.ID); err == nil {
		t.Fatal("past proposal applied")
	}
	fresh, err := resumed.GetJob(ctx, owner, job.ID)
	if err != nil || fresh.Revision != job.Revision+1 {
		t.Fatal("job revision was not fenced", fresh.Revision, err)
	}
	if fresh.Enabled || fresh.Authority != "approval" {
		t.Fatal("standing job authority revived")
	}
	if _, err = resumed.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: fresh.Revision, RequestID: "fresh-after-restore"}); err != nil {
		t.Fatal("fresh owner work was blocked", err)
	}
}

func TestPrepareRestoredStateFailureRollsBackAllChanges(t *testing.T) {
	e, p, _, _ := setupRun(t, false)
	ctx := context.Background()
	saveTestWebhook(t, e, p, "https://example.com/past-hook")
	restoreFixtureRow(t, e.State, "google_config", "main", "", "", map[string]any{"ClientSecret": 123})
	settingsBefore, _ := e.State.Get(ctx, "settings", "main")
	jobsBefore, _ := e.State.Scan(ctx, store.Query{Kind: "job"})
	stampRestoreEngineFixture(t, e)
	for _, instance := range []string{"wrong-installation", e.InstanceID} {
		if _, err := PrepareRestoredState(ctx, e.State, instance, strings.Repeat("d", 64), time.Now()); err == nil {
			t.Fatal("invalid restore state accepted")
		}
		after, _ := e.State.Get(ctx, "settings", "main")
		jobsAfter, _ := e.State.Scan(ctx, store.Query{Kind: "job"})
		if after.Version != settingsBefore.Version || !bytes.Equal(after.Payload, settingsBefore.Payload) || jobsAfter.Items[0].Version != jobsBefore.Items[0].Version {
			t.Fatal("partial reset committed")
		}
	}
	audits, _ := e.State.Scan(ctx, store.Query{Kind: "restore_audit"})
	if audits.Total != 0 {
		t.Fatal("failed restore recorded as success")
	}
}

func TestRestoreTerminalHistoryDoesNotConsumeActiveCapacity(t *testing.T) {
	e, _, job, _ := setupRun(t, false)
	previous := restoreIndexLimit
	restoreIndexLimit = 2
	defer func() { restoreIndexLimit = previous }()
	// More terminal history than the supported active capacity must not be read
	// into the reset. A small injected capacity keeps the fixture fast in CI.
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("history-%d", i)
		restoreFixtureRow(t, e.State, "run", id, job.ID, "succeeded", runRecord{View: model.Run{ID: id, JobID: job.ID, State: "succeeded"}})
		restoreFixtureRow(t, e.State, "schedule_claim", id, job.ID, "failed", scheduleClaim{JobID: job.ID, RunID: id})
		restoreFixtureRow(t, e.State, "credential", id, "", "revoked", map[string]any{"view": model.Credential{ID: id, Revoked: true}, "hash": ""})
	}
	restoreFixtureRow(t, e.State, "run", "active", job.ID, "queued", runRecord{View: model.Run{ID: "active", JobID: job.ID, State: "queued"}})
	restoreFixtureRow(t, e.State, "schedule_claim", "pending", job.ID, "pending", scheduleClaim{JobID: job.ID})
	restoreFixtureRow(t, e.State, "intent", "reviewed", "active", "needs_review", transfer.Intent{ID: "reviewed", RootID: "pilot", State: "needs_review", Fault: "prior forensic reason"})
	before, _ := e.State.Get(context.Background(), "intent", "reviewed")
	stampRestoreEngineFixture(t, e)
	report, err := PrepareRestoredState(context.Background(), e.State, e.InstanceID, strings.Repeat("d", 64), time.Now())
	if err != nil || report.Runs != 1 {
		t.Fatal("terminal history blocked restore", report.Runs, err)
	}
	after, _ := e.State.Get(context.Background(), "intent", "reviewed")
	if before.Version != after.Version || !bytes.Equal(before.Payload, after.Payload) {
		t.Fatal("existing recovery evidence was changed")
	}
}

func TestRestorePreservesPendingAndRefusesNewerDestinationEnrollment(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(fmt.Sprint(pending), func(t *testing.T) {
			ctx := context.Background()
			base := t.TempDir()
			key := bytes.Repeat([]byte{0x45}, 32)
			data, dest := filepath.Join(base, "original-state3"), filepath.Join(base, "destination")
			if err := os.Mkdir(dest, 0700); err != nil {
				t.Fatal(err)
			}
			state, err := store.Open(ctx, data, key)
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			options := Options{DataDirectory: data, ManagementToken: strings.Repeat("a", 64), Roots: []model.Root{{ID: "pilot", Path: dest}}}
			e, err := New(ctx, state, options)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			owner, _ := e.Auth.Authenticate(ctx, "Bearer "+options.ManagementToken)
			if pending {
				e.rootEnrollmentFault = func(point string) error {
					if point == "pending" {
						return errors.New("injected pending enrollment")
					}
					return nil
				}
			}
			_, err = e.EnrollRoot(ctx, owner, "pilot", "pilot", false)
			if (pending && err == nil) || (!pending && err != nil) {
				t.Fatal("enrollment fixture", err)
			}
			e.rootEnrollmentFault = nil
			parent := filepath.Join(base, "restore-target")
			stage := filepath.Join(parent, ".restore-stage-root-fixture")
			if err = os.MkdirAll(stage, 0700); err != nil {
				t.Fatal(err)
			}
			snapshot, err := state.BackupSnapshot(ctx, filepath.Join(stage, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			var markerBefore []byte
			if !pending {
				if err = os.Remove(filepath.Join(dest, rootMarkerName)); err != nil {
					t.Fatal(err)
				}
				if _, err = e.EnrollRoot(ctx, owner, "pilot", "pilot", true); err != nil {
					t.Fatal(err)
				}
				markerBefore, _ = os.ReadFile(filepath.Join(dest, rootMarkerName))
			}
			if err = e.Close(); err != nil {
				t.Fatal(err)
			}
			marker := []byte("owned-root-restore-request")
			for _, dir := range []string{parent, stage} {
				if err = os.WriteFile(filepath.Join(dir, store.RestorePendingFile), marker, 0600); err != nil {
					t.Fatal(err)
				}
			}
			staged, err := store.OpenRestoreStaging(ctx, stage, key, marker)
			if err != nil {
				t.Fatal(err)
			}
			defer staged.Close()
			if _, err = PrepareRestoredState(ctx, staged, e.InstanceID, snapshot.SHA256, time.Now()); err != nil {
				t.Fatal(err)
			}
			options.DataDirectory = stage
			restored, err := New(ctx, staged, options)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			if _, _, err = restored.Root("pilot"); err == nil {
				t.Fatal("pending or newer marker acquired availability")
			}
			row, err := staged.Get(ctx, rootBindingKind, "pilot")
			if err != nil {
				t.Fatal(err)
			}
			if pending {
				if row.State != "pending" {
					t.Fatal("pending binding auto-completed")
				}
				if _, err = os.Stat(filepath.Join(dest, rootMarkerName)); !os.IsNotExist(err) {
					t.Fatal("pending marker was created")
				}
			} else {
				markerAfter, _ := os.ReadFile(filepath.Join(dest, rootMarkerName))
				if !bytes.Equal(markerBefore, markerAfter) {
					t.Fatal("newer enrolled marker was altered")
				}
			}
		})
	}
}
