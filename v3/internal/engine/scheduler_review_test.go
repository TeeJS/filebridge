package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// brokenSource fails every listing for a reason that has nothing to do with sign-in.
type brokenSource struct{}

func (brokenSource) Metadata(context.Context, string, string) (drive.File, error) {
	return drive.File{}, errors.New("listing failed")
}
func (brokenSource) Children(context.Context, string, string) ([]drive.File, error) {
	return nil, errors.New("listing failed")
}
func (brokenSource) Open(context.Context, drive.File) (io.ReadCloser, error) {
	panic("a failed listing never downloads")
}

func reviewPut(t *testing.T, e *Engine, kind, id, jobID, state string, value any) {
	t.Helper()
	ctx := context.Background()
	r, err := store.Encode(kind, id, value)
	if err != nil {
		t.Fatal(err)
	}
	r.JobID, r.State = jobID, state
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		old, err := tx.Get(ctx, kind, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		_, err = tx.Put(ctx, r, old.Version)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
func reviewRuns(t *testing.T, e *Engine, p auth.Principal, jobID string) []model.Run {
	t.Helper()
	runs, err := e.ListRuns(context.Background(), p, jobID, "", 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	return runs.Items
}
func reviewClaims(t *testing.T, e *Engine, state string) []store.Record {
	t.Helper()
	rows, err := e.State.Scan(context.Background(), store.Query{Kind: "schedule_claim", State: state, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return rows.Items
}
func reviewCursor(t *testing.T, e *Engine, jobID string) (scheduleCursor, int64) {
	t.Helper()
	r, err := e.State.Get(context.Background(), "schedule_cursor", jobID)
	if err != nil {
		t.Fatal(err)
	}
	cursor, err := store.Decode[scheduleCursor](r)
	if err != nil {
		t.Fatal(err)
	}
	return cursor, r.Version
}
func reviewTick(t *testing.T, e *Engine, now time.Time) {
	t.Helper()
	if err := e.scheduleTick(context.Background(), now); err != nil {
		t.Fatalf("tick: %v", err)
	}
}

func TestSchedulerOneUnreadableJobDoesNotStopTheOthers(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	ctx := context.Background()
	// A newer job row that cannot be decoded is scanned first.
	other, err := e.SaveJob(ctx, p, "", 0, job.JobDraft)
	if err != nil {
		t.Fatal(err)
	}
	reviewPut(t, e, "job", other.ID, "", "enabled", "not a job record")
	if err = e.claimOccurrence(ctx, other.ID, anchor.Add(61*time.Second)); err == nil {
		t.Fatal("the unreadable job was expected to fail on its own")
	}
	reviewTick(t, e, anchor.Add(61*time.Second))
	if runs := reviewRuns(t, e, p, job.ID); len(runs) != 1 || runs[0].Trigger != "schedule" {
		t.Fatalf("the healthy job did not run: %+v", runs)
	}
}

func TestSchedulerOneBadClaimDoesNotStopTheOthers(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	now := anchor.Add(61 * time.Second)
	// Older than the real claim, so both are reached first.
	reviewPut(t, e, "schedule_claim", "unreadable-claim", job.ID, "pending", "not a claim")
	reviewPut(t, e, "schedule_claim", "orphan-claim", "0123456789abcdef0123456789abcdef", "pending", scheduleClaim{JobID: "0123456789abcdef0123456789abcdef", Revision: 1, Due: now, CreatedAt: now, Key: "k", RequestID: "schedule:orphan-claim"})
	// The unreadable pending claim counts as an overlap for its job, so claim directly.
	reviewPut(t, e, "schedule_claim", "real-claim", job.ID, "pending", scheduleClaim{JobID: job.ID, Revision: job.Revision, Due: now, CreatedAt: now, Key: "real", RequestID: "schedule:real-claim-0001"})
	if err := e.processClaims(context.Background(), func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if runs := reviewRuns(t, e, p, job.ID); len(runs) != 1 {
		t.Fatalf("a bad claim stopped the real one: %+v", runs)
	}
	orphan, err := e.State.Get(context.Background(), "schedule_claim", "orphan-claim")
	if err != nil || orphan.State != "retired" {
		t.Fatalf("a claim for a job that no longer exists was not retired: %q %v", orphan.State, err)
	}
	// Running again changes nothing.
	if err = e.processClaims(context.Background(), func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if runs := reviewRuns(t, e, p, job.ID); len(runs) != 1 {
		t.Fatal("the claim was processed twice")
	}
}

func TestSchedulerOnlyOwnerAndScheduledProposalsHoldTheSchedule(t *testing.T) {
	t.Run("agent proposal does not", func(t *testing.T) {
		e, p, job, anchor := scheduledJob(t, true)
		ctx := context.Background()
		created, err := e.CreateCredential(ctx, p, CredentialDraft{Name: "Agent", Scopes: []string{"jobs:read", "jobs:propose"}, JobIDs: []string{job.ID}})
		if err != nil {
			t.Fatal(err)
		}
		agent, err := e.Auth.Authenticate(ctx, "Bearer "+created.Token)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = e.Preview(ctx, agent, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "agent-holds-schedule-01"}); err != nil {
			t.Fatal(err)
		}
		reviewTick(t, e, anchor.Add(61*time.Second))
		if runs := reviewRuns(t, e, p, job.ID); len(runs) != 1 {
			t.Fatalf("an agent's pending proposal held the schedule back: %+v", runs)
		}
	})
	t.Run("owner proposal does", func(t *testing.T) {
		e, p, job, anchor := scheduledJob(t, true)
		ctx := context.Background()
		if _, err := e.Preview(ctx, p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "owner-holds-schedule-01"}); err != nil {
			t.Fatal(err)
		}
		reviewTick(t, e, anchor.Add(61*time.Second))
		if runs := reviewRuns(t, e, p, job.ID); len(runs) != 0 {
			t.Fatalf("a schedule ran over the owner's open preview: %+v", runs)
		}
		if len(reviewClaims(t, e, "skipped")) != 1 {
			t.Fatal("the held occurrence was not recorded as skipped")
		}
	})
}

func TestSchedulerFirstEnableOfAnOldJobIsNotABacklog(t *testing.T) {
	e, p, job, _ := scheduledJob(t, true)
	ctx := context.Background()
	edited := time.Now().UTC().Truncate(time.Second)
	old := edited.Add(-30 * 24 * time.Hour)
	// Created and given its schedule a month ago, last edited (enabled) just now.
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "job", job.ID)
		if err != nil {
			return err
		}
		saved, err := store.Decode[jobRecord](r)
		if err != nil {
			return err
		}
		saved.ScheduleAnchor, saved.View.UpdatedAt = old, edited
		next, err := store.Encode("job", job.ID, saved)
		if err != nil {
			return err
		}
		next.State = r.State
		_, err = tx.Put(ctx, next, r.Version)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewTick(t, e, edited.Add(time.Second))
	if len(reviewClaims(t, e, "")) != 0 || len(reviewRuns(t, e, p, job.ID)) != 0 {
		t.Fatal("enabling an old job ran a catch-up for the month it was not scheduled")
	}
	// The interval still counts from the original anchor: the next minute boundary runs.
	reviewTick(t, e, edited.Add(61*time.Second))
	runs := reviewRuns(t, e, p, job.ID)
	if len(runs) != 1 {
		t.Fatalf("the first occurrence after enabling did not run: %+v", runs)
	}
}

func TestSchedulerPauseKeepsAPendingClaim(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	ctx := context.Background()
	now := anchor.Add(61 * time.Second)
	if err := e.claimOccurrence(ctx, job.ID, now); err != nil {
		t.Fatal(err)
	}
	paused := true
	if _, err := e.PatchConfig(ctx, p, ConfigPatch{SchedulesPaused: &paused}); err != nil {
		t.Fatal(err)
	}
	reviewTick(t, e, now.Add(5*time.Second))
	if len(reviewClaims(t, e, "pending")) != 1 || len(reviewRuns(t, e, p, job.ID)) != 0 {
		t.Fatal("pause did not keep the pending claim untouched")
	}
	paused = false
	if _, err := e.PatchConfig(ctx, p, ConfigPatch{SchedulesPaused: &paused}); err != nil {
		t.Fatal(err)
	}
	reviewTick(t, e, now.Add(10*time.Second))
	if len(reviewRuns(t, e, p, job.ID)) != 1 {
		t.Fatal("the kept claim did not run after schedules were resumed")
	}
}

func TestSchedulerSignInFailureIsRecordedOnceUntilTheAccountChanges(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	e.Options.DriveSource = nil // no Google account is connected
	now := anchor.Add(61 * time.Second)
	reviewTick(t, e, now)
	runs := reviewRuns(t, e, p, job.ID)
	if len(runs) != 1 || runs[0].State != "needs_login" {
		t.Fatalf("the first sign-in failure was not recorded: %+v", runs)
	}
	cursor, version := reviewCursor(t, e, job.ID)
	if cursor.FenceAccount != "google" || cursor.FenceVersion != 0 {
		t.Fatalf("no hold was placed on the job: %+v", cursor)
	}
	for minute := 1; minute <= 30; minute++ {
		reviewTick(t, e, now.Add(time.Duration(minute)*time.Minute))
	}
	if len(reviewRuns(t, e, p, job.ID)) != 1 || len(reviewClaims(t, e, "")) != 1 {
		t.Fatal("a disconnected account produced a failure for every occurrence")
	}
	if _, after := reviewCursor(t, e, job.ID); after != version {
		t.Fatal("the held job kept rewriting its cursor")
	}
	// The account record changes (here: it appears, still not usable). The hold lifts
	// and one more attempt is made and recorded.
	reviewPut(t, e, "account", "google", "", "disconnected", googleAccount{View: model.Account{ID: "google", Provider: "drive", Label: "Google Drive", State: "disconnected"}})
	reviewTick(t, e, now.Add(31*time.Minute))
	if len(reviewRuns(t, e, p, job.ID)) != 2 {
		t.Fatal("the schedule did not try again after the account changed")
	}
	if cursor, _ = reviewCursor(t, e, job.ID); cursor.FenceVersion == 0 || cursor.FenceAccount != "google" {
		t.Fatalf("the second failure did not hold at the new account version: %+v", cursor)
	}
	reviewTick(t, e, now.Add(40*time.Minute))
	if len(reviewRuns(t, e, p, job.ID)) != 2 {
		t.Fatal("the hold did not apply again")
	}
	// The hold is also limited in time, so nothing can leave a schedule stopped for good.
	reviewTick(t, e, now.Add(31*time.Minute+scheduleFenceLimit+time.Minute))
	if len(reviewRuns(t, e, p, job.ID)) != 3 {
		t.Fatal("the hold outlived its time limit")
	}
}

func TestSchedulerEditClearsASignInHold(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	ctx := context.Background()
	source := e.Options.DriveSource
	e.Options.DriveSource = nil
	reviewTick(t, e, anchor.Add(61*time.Second))
	if len(reviewRuns(t, e, p, job.ID)) != 1 {
		t.Fatal("no failure recorded")
	}
	e.Options.DriveSource = source
	draft := job.JobDraft
	draft.Name = "Edited after a failure"
	job, err := e.SaveJob(ctx, p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	edited := time.Now().UTC()
	// Occurrences stay on the original minute grid; the one after the edit runs.
	next := anchor.Add(time.Duration(edited.Sub(anchor)/time.Minute+1) * time.Minute)
	reviewTick(t, e, next.Add(time.Second))
	runs := reviewRuns(t, e, p, job.ID)
	if len(runs) != 2 {
		t.Fatalf("an edited job stayed held: %+v", runs)
	}
	if cursor, _ := reviewCursor(t, e, job.ID); cursor.FenceAccount != "" || cursor.Revision != job.Revision {
		t.Fatalf("the hold survived the edit: %+v", cursor)
	}
}

func TestSchedulerCursorFarInTheFutureIsResetWithoutRunning(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	now := anchor.Add(61 * time.Second)
	// A small step back of the clock: nothing happens and nothing is rewritten.
	reviewPut(t, e, "schedule_cursor", job.ID, job.ID, "", scheduleCursor{Revision: job.Revision, Cursor: now.Add(2 * time.Minute)})
	_, version := reviewCursor(t, e, job.ID)
	reviewTick(t, e, now)
	cursor, after := reviewCursor(t, e, job.ID)
	if after != version || !cursor.Cursor.Equal(now.Add(2*time.Minute)) || len(reviewClaims(t, e, "")) != 0 {
		t.Fatal("a cursor slightly ahead of the clock was rewound")
	}
	// Written while the clock was a year ahead.
	reviewPut(t, e, "schedule_cursor", job.ID, job.ID, "", scheduleCursor{Revision: job.Revision, Cursor: now.Add(365 * 24 * time.Hour), LastKey: "from-the-future"})
	reviewTick(t, e, now)
	cursor, _ = reviewCursor(t, e, job.ID)
	if !cursor.Cursor.Equal(now) {
		t.Fatalf("a cursor far in the future was left in place: %v", cursor.Cursor)
	}
	if len(reviewClaims(t, e, "")) != 0 || len(reviewRuns(t, e, p, job.ID)) != 0 {
		t.Fatal("resetting the cursor ran something")
	}
	reviewTick(t, e, now.Add(time.Minute))
	if len(reviewRuns(t, e, p, job.ID)) != 1 {
		t.Fatal("the schedule did not resume after the reset")
	}
}

func TestSchedulerCursorIsNotRewrittenEveryPoll(t *testing.T) {
	e, _, job, anchor := scheduledJob(t, false)
	// Occurrences fall at anchor+60s, +120s, ...
	now := anchor.Add(61 * time.Second)
	reviewTick(t, e, now)
	_, version := reviewCursor(t, e, job.ID)
	for seconds := 5; seconds <= 55; seconds += 5 {
		reviewTick(t, e, now.Add(time.Duration(seconds)*time.Second))
	}
	if _, after := reviewCursor(t, e, job.ID); after != version {
		t.Fatalf("the cursor was written %d times in a minute with nothing due", after-version)
	}
	// The next occurrence is passed, so the cursor moves.
	reviewTick(t, e, now.Add(60*time.Second))
	cursor, after := reviewCursor(t, e, job.ID)
	if after == version || !cursor.Cursor.Equal(now.Add(60*time.Second)) {
		t.Fatal("the cursor did not move when an occurrence came due")
	}
}

func TestSchedulerQuietCursorStillMovesOnceAMinute(t *testing.T) {
	e, p, job, _ := scheduledJob(t, false)
	ctx := context.Background()
	draft := job.JobDraft
	draft.Schedule.EveryMinutes = 24 * 60
	job, err := e.SaveJob(ctx, p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(time.Second)
	reviewTick(t, e, now)
	_, version := reviewCursor(t, e, job.ID)
	reviewTick(t, e, now.Add(30*time.Second))
	if _, after := reviewCursor(t, e, job.ID); after != version {
		t.Fatal("a quiet cursor was rewritten within the minute")
	}
	reviewTick(t, e, now.Add(scheduleCursorRefresh))
	cursor, after := reviewCursor(t, e, job.ID)
	if after == version || !cursor.Cursor.Equal(now.Add(scheduleCursorRefresh)) {
		t.Fatal("a quiet cursor was not moved forward after a minute")
	}
	if len(reviewClaims(t, e, "")) != 0 {
		t.Fatal("a daily job claimed an occurrence within its first minutes")
	}
}

func TestSchedulerUsesTheCurrentTimeForEachClaim(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	e.Options.DriveSource = brokenSource{}
	ctx := context.Background()
	start := anchor.Add(61 * time.Second)
	if err := e.claimOccurrence(ctx, job.ID, start); err != nil {
		t.Fatal(err)
	}
	// Every reading of the clock is ten minutes later, as if planning were slow.
	reading := start
	clock := func() time.Time { reading = reading.Add(10 * time.Minute); return reading }
	if err := e.processClaims(ctx, clock); err != nil {
		t.Fatal(err)
	}
	pending := reviewClaims(t, e, "pending")
	if len(pending) != 1 {
		t.Fatalf("a first transient failure did not stay pending: %d", len(pending))
	}
	claim, err := store.Decode[scheduleClaim](pending[0])
	if err != nil {
		t.Fatal(err)
	}
	if claim.Attempts != 1 || !claim.RetryAt.Equal(reading.Add(30*time.Second)) {
		t.Fatalf("retry was not timed from the moment the attempt ended: attempts %d, retry %v, clock %v", claim.Attempts, claim.RetryAt, reading)
	}
	// The claim is now older than its lifetime, so the next failure is final and visible.
	if err = e.processClaims(ctx, clock); err != nil {
		t.Fatal(err)
	}
	runs := reviewRuns(t, e, p, job.ID)
	if len(runs) != 1 || runs[0].State != "failed" || runs[0].Trigger != "schedule" {
		t.Fatalf("an expired claim was not recorded as failed: %+v", runs)
	}
	if cursor, _ := reviewCursor(t, e, job.ID); cursor.FenceAccount != "" {
		t.Fatal("a failure that was not about sign-in placed a sign-in hold")
	}
}

func TestSchedulerTransientFailureGetsThreeAttempts(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	e.Options.DriveSource = brokenSource{}
	now := anchor.Add(61 * time.Second)
	reviewTick(t, e, now)
	reviewTick(t, e, now.Add(10*time.Second)) // before the retry time: no attempt
	reviewTick(t, e, now.Add(31*time.Second))
	if len(reviewRuns(t, e, p, job.ID)) != 0 || len(reviewClaims(t, e, "pending")) != 1 {
		t.Fatal("the claim did not survive two transient failures")
	}
	reviewTick(t, e, now.Add(62*time.Second))
	runs := reviewRuns(t, e, p, job.ID)
	if len(runs) != 1 || runs[0].State != "failed" {
		t.Fatalf("the third failure was not final: %+v", runs)
	}
}

func TestSchedulerCapacityRefusalWaitsWithoutUsingAnAttempt(t *testing.T) {
	previous := scheduleRetryLater
	t.Cleanup(func() { scheduleRetryLater = previous })
	scheduleRetryLater = func(err error) bool { return err != nil }
	e, p, job, anchor := scheduledJob(t, true)
	source := e.Options.DriveSource
	e.Options.DriveSource = brokenSource{}
	now := anchor.Add(61 * time.Second)
	for i := 0; i < 8; i++ {
		reviewTick(t, e, now.Add(time.Duration(i)*11*time.Second))
	}
	pending := reviewClaims(t, e, "pending")
	if len(pending) != 1 || len(reviewRuns(t, e, p, job.ID)) != 0 {
		t.Fatal("a claim that was only told to wait was failed")
	}
	claim, err := store.Decode[scheduleClaim](pending[0])
	if err != nil || claim.Attempts != 0 {
		t.Fatalf("waiting used up attempts: %d %v", claim.Attempts, err)
	}
	// Once there is room, the same claim runs.
	e.Options.DriveSource = source
	reviewTick(t, e, now.Add(2*time.Minute))
	runs := reviewRuns(t, e, p, job.ID)
	if len(runs) != 1 || runs[0].State != "queued" {
		t.Fatalf("the waiting claim did not run: %+v", runs)
	}
}

func TestSchedulerKeepsTryingUntilTheNextOccurrence(t *testing.T) {
	previous := scheduleRetryLater
	t.Cleanup(func() { scheduleRetryLater = previous })
	scheduleRetryLater = func(err error) bool { return err != nil }
	e, p, job, anchor := scheduledJob(t, true)
	draft := job.JobDraft
	draft.Schedule.EveryMinutes = 240
	job, err := e.SaveJob(context.Background(), p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	setScheduleAnchor(t, e, job.ID, anchor)
	source := e.Options.DriveSource
	e.Options.DriveSource = brokenSource{}
	first := anchor.Add(240*time.Minute + time.Second)
	for _, after := range []time.Duration{0, time.Hour, 3 * time.Hour} {
		reviewTick(t, e, first.Add(after))
		if len(reviewClaims(t, e, "pending")) != 1 || len(reviewRuns(t, e, p, job.ID)) != 0 {
			t.Fatalf("gave up after %s", after)
		}
	}
	reviewTick(t, e, first.Add(239*time.Minute))
	if runs := reviewRuns(t, e, p, job.ID); len(runs) != 1 || runs[0].State != "failed" {
		t.Fatalf("still waiting when the next one is due: %+v", runs)
	}
	e.Options.DriveSource = source
	reviewTick(t, e, first.Add(240*time.Minute))
	if runs := reviewRuns(t, e, p, job.ID); len(runs) != 2 {
		t.Fatalf("the next occurrence did not run: %+v", runs)
	}
}

func TestAnOwnersOldPreviewWaitsWithoutHoldingAnythingBack(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	ctx := context.Background()
	preview := func(request string) model.Proposal {
		t.Helper()
		proposal, err := e.Preview(ctx, p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: request})
		if err != nil {
			t.Fatal(err)
		}
		return proposal
	}
	status := func(id string) string {
		t.Helper()
		row, err := e.State.Get(ctx, "proposal", id)
		if err != nil {
			t.Fatal(err)
		}
		return row.State
	}
	old := preview("owner-old-preview-01")
	if time.Until(old.ExpiresAt) < 6*24*time.Hour {
		t.Fatal("the owner's preview expires too soon", old.ExpiresAt)
	}
	// As if it was made an hour ago.
	if err := e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := tx.Get(ctx, "proposal", old.ID)
		if err != nil {
			return err
		}
		saved, err := store.Decode[proposalRecord](row)
		if err != nil {
			return err
		}
		saved.View.CreatedAt = saved.View.CreatedAt.Add(-time.Hour)
		next, err := store.Encode("proposal", old.ID, saved)
		if err != nil {
			return err
		}
		next.JobID, next.State, next.RequestKey = row.JobID, row.State, row.RequestKey
		_, err = tx.Put(ctx, next, row.Version)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reviewTick(t, e, anchor.Add(61*time.Second))
	if runs := reviewRuns(t, e, p, job.ID); len(runs) != 1 {
		t.Fatalf("an old preview held the schedule back: %+v", runs)
	}
	if status(old.ID) != "pending" {
		t.Fatal("the old preview is gone")
	}
	recent := preview("owner-new-preview-01")
	preview("owner-new-preview-02")
	if status(old.ID) != "stale" || status(recent.ID) != "pending" {
		t.Fatal("old and recent:", status(old.ID), status(recent.ID))
	}
}

func TestSchedulerWaitingIsStillBoundedByTheClaimLifetime(t *testing.T) {
	previous := scheduleRetryLater
	t.Cleanup(func() { scheduleRetryLater = previous })
	scheduleRetryLater = func(err error) bool { return err != nil }
	e, p, job, anchor := scheduledJob(t, true)
	e.Options.DriveSource = brokenSource{}
	now := anchor.Add(61 * time.Second)
	reviewTick(t, e, now)
	reviewTick(t, e, now.Add(scheduleClaimLife+time.Minute))
	runs := reviewRuns(t, e, p, job.ID)
	if len(runs) != 1 || runs[0].State != "failed" {
		t.Fatalf("a claim waited past its lifetime: %+v", runs)
	}
}

func TestSchedulerPrunesOldFinishedClaimsInBoundedPasses(t *testing.T) {
	e, _, job, _ := scheduledJob(t, true)
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.Add(-scheduleClaimKeep - time.Hour)
	states := []string{"applied", "skipped", "retired", "failed", "awaiting_approval"}
	total := schedulePruneBatch + 25
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		put := func(id, state string, created time.Time) error {
			r, err := store.Encode("schedule_claim", id, scheduleClaim{JobID: job.ID, Revision: job.Revision, Due: created, CreatedAt: created, Key: id, RequestID: "schedule:" + id})
			if err != nil {
				return err
			}
			r.JobID, r.State = job.ID, state
			_, err = tx.Put(ctx, r, 0)
			return err
		}
		for i := 0; i < total; i++ {
			if err := put(fmt.Sprintf("old-%04d", i), states[i%len(states)], old); err != nil {
				return err
			}
		}
		if err := put("old-pending", "pending", old); err != nil {
			return err
		}
		return put("recent-applied", "applied", now.Add(-time.Hour))
	})
	if err != nil {
		t.Fatal(err)
	}
	removed, err := e.pruneScheduleClaims(ctx, now)
	if err != nil || removed != schedulePruneBatch {
		t.Fatalf("first pass removed %d, want the batch of %d: %v", removed, schedulePruneBatch, err)
	}
	removed, err = e.pruneScheduleClaims(ctx, now)
	if err != nil || removed != total-schedulePruneBatch {
		t.Fatalf("second pass removed %d, want %d: %v", removed, total-schedulePruneBatch, err)
	}
	if removed, err = e.pruneScheduleClaims(ctx, now); err != nil || removed != 0 {
		t.Fatalf("third pass removed %d: %v", removed, err)
	}
	for _, id := range []string{"old-pending", "recent-applied"} {
		if _, err = e.State.Get(ctx, "schedule_claim", id); err != nil {
			t.Fatalf("%s was removed: %v", id, err)
		}
	}
	if left := reviewClaims(t, e, ""); len(left) != 2 {
		t.Fatalf("%d claims left, want 2", len(left))
	}
}
