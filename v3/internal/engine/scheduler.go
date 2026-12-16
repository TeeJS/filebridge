package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/schedule"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

const (
	schedulePoll = 5 * time.Second
	// A cursor further ahead of the clock than this was written while the clock was
	// wrong; waiting for real time to pass it would silently stop the job.
	scheduleFutureLimit = 5 * time.Minute
	// With nothing due, the cursor is still moved forward this often.
	scheduleCursorRefresh = time.Minute
	// A sign-in failure holds a job's schedule until its account changes, and at most this long.
	scheduleFenceLimit = 6 * time.Hour
	// An occurrence that cannot start keeps trying until the next one is due, and at
	// least this long; after this long it tries once a minute.
	scheduleClaimLife  = 30 * time.Minute
	scheduleClaimKeep = 7 * 24 * time.Hour
	schedulePruneBatch = 200
	schedulePruneEvery = time.Hour
)

// scheduleRetryLater reports a refusal that says nothing about the job itself, such
// as every preview slot being busy. Those wait and try again without using up one
// of the claim's attempts. The engine replaces this with its own test.
var scheduleRetryLater = retryPreviewLater

type scheduleCursor struct {
	Revision int64
	Cursor   time.Time
	LastKey  string
	// After a sign-in failure: the account the job needs, that account record's
	// version at the time, and when the failure was recorded.
	FenceAccount string
	FenceVersion int64
	FenceAt      time.Time
}
type scheduleClaim struct {
	JobID                   string
	Revision                int64
	Due, CreatedAt, RetryAt time.Time
	Key, RequestID          string
	ProposalID, RunID       string
	Attempts                int
}

// scheduleLoop only reads the clock: it records which occurrences came due. It never
// waits on a provider, so one slow source cannot make another job late. Nothing
// starts by import/New.
func (e *Engine) scheduleLoop(ctx context.Context) {
	ticker := time.NewTicker(schedulePoll)
	defer ticker.Stop()
	var pruned time.Time
	for {
		if ctx.Err() != nil {
			return
		}
		now := time.Now().UTC()
		if err := e.claimDue(ctx, now); err != nil && ctx.Err() == nil {
			slog.Error("schedule_claim_pass_failed", "error_type", fmt.Sprintf("%T", err))
		}
		if now.Sub(pruned) >= schedulePruneEvery {
			pruned = now
			if _, err := e.pruneScheduleClaims(ctx, now); err != nil && ctx.Err() == nil {
				slog.Error("schedule_prune_failed", "error_type", fmt.Sprintf("%T", err))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// scheduleClaimsLoop does the provider work for claimed occurrences: planning,
// queueing and retries. It runs apart from scheduleLoop and from the transfer executor.
func (e *Engine) scheduleClaimsLoop(ctx context.Context) {
	ticker := time.NewTicker(schedulePoll)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		if err := e.processClaims(ctx, func() time.Time { return time.Now().UTC() }); err != nil && ctx.Err() == nil {
			slog.Error("schedule_process_pass_failed", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// scheduleTick runs one claim pass and one processing pass at a fixed instant. The
// runtime uses the two loops above; this is for deterministic tests.
func (e *Engine) scheduleTick(ctx context.Context, now time.Time) error {
	if err := e.claimDue(ctx, now); err != nil {
		return err
	}
	return e.processClaims(ctx, func() time.Time { return now })
}

func (e *Engine) scheduleAllowed(ctx context.Context, id string, revision int64) error {
	return e.State.Update(ctx, func(tx *store.Tx) error { return e.scheduleAllowedTx(ctx, tx, id, revision, true) })
}
func (e *Engine) scheduleAllowedTx(ctx context.Context, tx *store.Tx, id string, revision int64, checkPause bool) error {
	r, err := tx.Get(ctx, "job", id)
	if err != nil {
		return err
	}
	job, err := store.Decode[jobRecord](r)
	if err != nil {
		return err
	}
	if r.State == "deleted" || !job.View.Enabled || job.OwnerID != e.InstanceID || job.View.Revision != revision || job.View.Schedule.Kind == schedule.KindManual {
		return fail("stale_proposal", "This scheduled job is disabled, changed or owned by another installation.")
	}
	if checkPause {
		r, err := tx.Get(ctx, "settings", "main")
		if err != nil {
			return err
		}
		saved, err := store.Decode[settings](r)
		if err != nil {
			return err
		}
		if saved.SchedulesPaused {
			return fail("unavailable", "Schedules are paused.")
		}
	}
	return nil
}

// claimDue looks at every enabled job once. A job that cannot be read or decided is
// logged and passed over; it never stops the jobs after it.
func (e *Engine) claimDue(ctx context.Context, now time.Time) error {
	jobs, err := e.State.Scan(ctx, store.Query{Kind: "job", State: "enabled", Limit: 100000})
	if err != nil {
		return err
	}
	if jobs.Total > len(jobs.Items) {
		return fail("unavailable", "Too many jobs for this installation.")
	}
	for _, row := range jobs.Items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = e.claimOccurrence(ctx, row.ID, now); err != nil && ctx.Err() == nil {
			slog.Warn("schedule_job_skipped", "job", row.ID, "error_type", fmt.Sprintf("%T", err))
		}
	}
	return ctx.Err()
}

// processClaims works through the pending claims, oldest first. clock is read for
// each claim, because the one before it may have taken minutes. A crash after a
// claim was committed resumes that exact request rather than creating another.
func (e *Engine) processClaims(ctx context.Context, clock func() time.Time) error {
	e.scheduleMu.Lock()
	defer e.scheduleMu.Unlock()
	claims, err := e.State.Scan(ctx, store.Query{Kind: "schedule_claim", State: "pending", Limit: 100000})
	if err != nil {
		return err
	}
	for i := len(claims.Items) - 1; i >= 0; i-- {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		row := claims.Items[i]
		claim, err := store.Decode[scheduleClaim](row)
		if err != nil {
			slog.Warn("schedule_claim_unreadable", "claim", row.ID, "error_type", fmt.Sprintf("%T", err))
			continue
		}
		if clock().Before(claim.RetryAt) {
			continue
		}
		if err = e.processScheduleClaim(ctx, row, claim, clock); err != nil && ctx.Err() == nil {
			slog.Warn("schedule_claim_failed", "claim", row.ID, "job", claim.JobID, "error_type", fmt.Sprintf("%T", err))
		}
	}
	return ctx.Err()
}

// scheduleAccount names the account record a job signs in with.
func scheduleAccount(job jobRecord) string { return sourceAccount(job.View.JobDraft) }

// accountVersion is the stored version of an account record, or 0 when there is none.
func accountVersion(ctx context.Context, tx *store.Tx, id string) (int64, error) {
	r, err := tx.Get(ctx, "account", id)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	return r.Version, err
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (e *Engine) claimOccurrence(ctx context.Context, id string, now time.Time) error {
	return e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := tx.Get(ctx, "job", id)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		job, err := store.Decode[jobRecord](row)
		if err != nil {
			return err
		}
		if row.State != "enabled" || !job.View.Enabled || job.OwnerID != e.InstanceID || job.View.Schedule.Kind == schedule.KindManual {
			return nil
		}
		settingsRow, err := tx.Get(ctx, "settings", "main")
		if err != nil {
			return err
		}
		saved, err := store.Decode[settings](settingsRow)
		if err != nil {
			return err
		}
		if saved.SchedulesPaused {
			return nil
		}
		// A job is accounted from the later of its schedule anchor and its last edit.
		// Enabling a job that was created long ago must not look like a backlog, and an
		// edit invalidates old authorization. The anchor itself is kept, so a name or
		// source edit does not shift an interval.
		fresh := scheduleCursor{Revision: job.View.Revision, Cursor: later(job.ScheduleAnchor, job.View.UpdatedAt)}
		cursor, changed := fresh, true
		cursorRow, err := tx.Get(ctx, "schedule_cursor", id)
		if err == nil {
			cursor, err = store.Decode[scheduleCursor](cursorRow)
			if err != nil {
				return err
			}
			changed = false
			if cursor.Revision != job.View.Revision {
				cursor, changed = fresh, true
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		put := func() error {
			next, err := store.Encode("schedule_cursor", id, cursor)
			if err != nil {
				return err
			}
			next.JobID = id
			_, err = tx.Put(ctx, next, cursorRow.Version)
			return err
		}
		if cursor.Cursor.After(now) {
			if cursor.Cursor.Sub(now) <= scheduleFutureLimit {
				return nil // a small clock rollback never rewinds a cursor
			}
			// The cursor was written while the clock was far ahead. Start again from
			// the present without running anything for the time in between.
			slog.Warn("schedule_cursor_reset", "job", id)
			cursor.Cursor = now
			return put()
		}
		if cursor.FenceAccount != "" {
			version, err := accountVersion(ctx, tx, cursor.FenceAccount)
			if err != nil {
				return err
			}
			if version == cursor.FenceVersion && now.Sub(cursor.FenceAt) < scheduleFenceLimit {
				// Still waiting for sign-in. The cursor stays where it is, so the missed
				// policy decides what happens once the account is connected again.
				return nil
			}
			cursor.FenceAccount, cursor.FenceVersion, cursor.FenceAt = "", 0, time.Time{}
			changed = true
		}
		decision, err := schedule.Decide(job.View.Schedule, job.ScheduleAnchor, cursor.Cursor, now, cursor.LastKey, 2*schedulePoll)
		if err != nil {
			return err
		}
		passed := decision.Emit || decision.Skipped || decision.Duplicate
		if !passed && !changed && now.Sub(cursor.Cursor) < scheduleCursorRefresh {
			// Nothing came due, so the same cursor gives the same answer next time.
			return nil
		}
		cursor.Cursor = now
		if decision.Emit {
			cursor.LastKey = decision.Key
			claimID := model.RequestKey(id, fmt.Sprintf("%d:%s", job.View.Revision, decision.Key))
			if _, err = tx.Get(ctx, "schedule_claim", claimID); errors.Is(err, store.ErrNotFound) {
				state := "pending"
				for _, kindState := range [][2]string{{"run", "queued"}, {"run", "running"}, {"schedule_claim", "pending"}} {
					rows, err := tx.Scan(ctx, store.Query{Kind: kindState[0], JobID: id, State: kindState[1], Limit: 1})
					if err != nil {
						return err
					}
					if rows.Total > 0 {
						state = "skipped"
					}
				}
				// One current owner-review request is sufficient; do not flood Inbox with
				// another preview each minute while a person is away. Only the schedule's
				// own previews and the owner's count: an agent's proposal must not be able
				// to hold the schedule back.
				for _, proposalState := range []string{"pending", "approved"} {
					rows, err := tx.Scan(ctx, store.Query{Kind: "proposal", JobID: id, State: proposalState, Limit: 100})
					if err != nil {
						return err
					}
					for _, row := range rows.Items {
						proposal, err := store.Decode[proposalRecord](row)
						if err != nil {
							return err
						}
						if !proposal.Scheduled && (proposal.ActorID != "management" || now.Sub(proposal.View.CreatedAt) >= ownerAttention) {
							continue
						}
						if proposal.View.ExpectedRevision == job.View.Revision && now.Before(proposal.View.ExpiresAt) {
							state = "skipped"
						}
					}
				}
				claim := scheduleClaim{JobID: id, Revision: job.View.Revision, Due: decision.Due, CreatedAt: now, Key: decision.Key, RequestID: "schedule:" + claimID}
				r, err := store.Encode("schedule_claim", claimID, claim)
				if err != nil {
					return err
				}
				r.JobID, r.State = id, state
				if _, err = tx.Put(ctx, r, 0); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
		}
		return put()
	})
}

func (e *Engine) processScheduleClaim(ctx context.Context, row store.Record, claim scheduleClaim, clock func() time.Time) error {
	if err := e.scheduleAllowed(ctx, claim.JobID, claim.Revision); err != nil {
		// Pause preserves a pending claim. A revision or owner change, or a job that
		// no longer exists, retires it.
		var failure *Error
		switch {
		case errors.Is(err, store.ErrNotFound):
			return e.saveScheduleClaim(ctx, row, claim, "retired", false, nil, clock())
		case errors.As(err, &failure) && failure.Code == "unavailable":
			return nil
		case errors.As(err, &failure):
			return e.saveScheduleClaim(ctx, row, claim, "retired", false, nil, clock())
		}
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, e.PreviewLimit())
	defer cancel()
	p := e.Auth.Scheduler(claim.JobID)
	proposal, err := e.Preview(bounded, p, claim.JobID, model.PreviewRequest{ExpectedRevision: claim.Revision, RequestID: claim.RequestID})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		claim.ProposalID = proposal.ID
		jobRow, readErr := e.State.Get(ctx, "job", claim.JobID)
		if errors.Is(readErr, store.ErrNotFound) {
			return e.saveScheduleClaim(ctx, row, claim, "retired", false, nil, clock())
		}
		if readErr != nil {
			return readErr
		}
		job, readErr := store.Decode[jobRecord](jobRow)
		if readErr != nil {
			return readErr
		}
		if job.View.Authority != "autonomous" {
			return e.saveScheduleClaim(ctx, row, claim, "awaiting_approval", false, nil, clock())
		}
		var run model.Run
		run, err = e.ApplyProposal(bounded, p, proposal.ID)
		if err == nil {
			claim.RunID = run.ID
			return e.saveScheduleClaim(ctx, row, claim, "applied", false, nil, clock())
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	// Planning may have taken minutes; judge age and the next try from the time now.
	now := clock()
	var stopped *Error
	if errors.As(err, &stopped) && stopped.Code == "cancelled" {
		// The owner stopped this occurrence. The next scheduled time is unaffected.
		return e.saveScheduleClaim(ctx, row, claim, "retired", false, nil, now)
	}
	expired := now.After(e.claimDeadline(ctx, claim))
	if scheduleRetryLater(err) && !expired {
		claim.RetryAt = now.Add(2 * schedulePoll)
		if now.Sub(claim.CreatedAt) > scheduleClaimLife {
			claim.RetryAt = now.Add(time.Minute)
		}
		return e.saveScheduleClaim(ctx, row, claim, "pending", false, nil, now)
	}
	claim.Attempts++
	if isNeedsLogin(err) || claim.Attempts >= 3 || expired {
		return e.saveScheduleClaim(ctx, row, claim, "failed", true, err, now)
	}
	claim.RetryAt = now.Add(30 * time.Second)
	return e.saveScheduleClaim(ctx, row, claim, "pending", false, nil, now)
}

// claimDeadline is when an occurrence that still could not start gives up: just before
// the job's next one is due, so that it doesn't stand in that one's way.
func (e *Engine) claimDeadline(ctx context.Context, claim scheduleClaim) time.Time {
	least := claim.CreatedAt.Add(scheduleClaimLife)
	row, err := e.State.Get(ctx, "job", claim.JobID)
	if err != nil {
		return least
	}
	job, err := store.Decode[jobRecord](row)
	if err != nil {
		return least
	}
	next, found, err := schedule.NextAfter(job.View.Schedule, job.ScheduleAnchor, later(claim.Due, claim.CreatedAt))
	if err != nil || !found {
		return least
	}
	// Tries are up to a minute apart, so the last one falls before the next occurrence.
	return later(least, next.Add(-time.Minute-2*schedulePoll))
}

func (e *Engine) saveScheduleClaim(ctx context.Context, row store.Record, claim scheduleClaim, state string, recordFailure bool, cause error, now time.Time) error {
	var failedRun model.Run
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		failedRun = model.Run{}
		current, err := tx.Get(ctx, "schedule_claim", row.ID)
		if err != nil {
			return err
		}
		if current.Version != row.Version {
			return store.ErrConflict
		}
		saved := claim
		if recordFailure {
			name := ""
			jobRow, err := tx.Get(ctx, "job", claim.JobID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if err == nil {
				job, err := store.Decode[jobRecord](jobRow)
				if err != nil {
					return err
				}
				name = job.View.Name
				if isNeedsLogin(cause) {
					if err = e.fenceSchedule(ctx, tx, job, claim, now); err != nil {
						return err
					}
				}
			}
			finished := time.Now().UTC()
			runState := "failed"
			if isNeedsLogin(cause) {
				runState = "needs_login"
			}
			failedRun = model.Run{ID: model.RequestKey("schedule_failure", row.ID), JobID: claim.JobID, JobName: name, Revision: claim.Revision, Trigger: "schedule", State: runState, CreatedAt: claim.CreatedAt, FinishedAt: &finished, Error: safeMessage(cause), Warnings: []string{}}
			r, err := store.Encode("run", failedRun.ID, runRecord{View: failedRun})
			if err != nil {
				return err
			}
			r.JobID, r.State = claim.JobID, runState
			if _, err = tx.Put(ctx, r, 0); err != nil {
				return err
			}
			if err = e.notificationForRun(ctx, tx, failedRun); err != nil {
				return err
			}
			saved.RunID = failedRun.ID
		}
		next, err := store.Encode("schedule_claim", row.ID, saved)
		if err != nil {
			return err
		}
		next.JobID, next.State = claim.JobID, state
		_, err = tx.Put(ctx, next, current.Version)
		return err
	})
	if err == nil && failedRun.ID != "" {
		e.Events.Publish(events.Change{Kind: "run", ID: failedRun.ID, JobID: claim.JobID})
	}
	return err
}

// fenceSchedule holds a job's schedule after a sign-in failure. One failure is
// recorded; later occurrences wait until the account record changes (someone signs
// in, disconnects or a token is renewed) or scheduleFenceLimit passes, so a
// disconnected account does not fill History with one failure per occurrence.
func (e *Engine) fenceSchedule(ctx context.Context, tx *store.Tx, job jobRecord, claim scheduleClaim, now time.Time) error {
	cursorRow, err := tx.Get(ctx, "schedule_cursor", claim.JobID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	cursor, err := store.Decode[scheduleCursor](cursorRow)
	if err != nil {
		return err
	}
	if cursor.Revision != claim.Revision || job.View.Revision != claim.Revision {
		return nil // the job was edited; the new revision starts without a fence
	}
	account := scheduleAccount(job)
	version, err := accountVersion(ctx, tx, account)
	if err != nil {
		return err
	}
	cursor.FenceAccount, cursor.FenceVersion, cursor.FenceAt = account, version, now
	next, err := store.Encode("schedule_cursor", claim.JobID, cursor)
	if err != nil {
		return err
	}
	next.JobID = claim.JobID
	_, err = tx.Put(ctx, next, cursorRow.Version)
	return err
}

// pruneScheduleClaims removes finished claims older than scheduleClaimKeep, at most
// schedulePruneBatch a pass, oldest first. Pending claims are never removed. It
// returns how many were removed.
func (e *Engine) pruneScheduleClaims(ctx context.Context, now time.Time) (int, error) {
	finished := store.Query{Kind: "schedule_claim", ExcludeStates: []string{"pending"}, Limit: 1}
	count, err := e.State.Scan(ctx, finished)
	if err != nil {
		return 0, err
	}
	// Scans return the newest first, so the oldest are the last page.
	finished.Limit = schedulePruneBatch
	if count.Total > schedulePruneBatch {
		finished.Offset = count.Total - schedulePruneBatch
	}
	rows, err := e.State.Scan(ctx, finished)
	if err != nil {
		return 0, err
	}
	removed := 0
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		removed = 0
		for _, row := range rows.Items {
			claim, err := store.Decode[scheduleClaim](row)
			if err != nil || now.Sub(claim.CreatedAt) <= scheduleClaimKeep {
				continue
			}
			current, err := tx.Get(ctx, row.Kind, row.ID)
			if errors.Is(err, store.ErrNotFound) || (err == nil && (current.Version != row.Version || current.State == "pending")) {
				continue
			}
			if err != nil {
				return err
			}
			if err = tx.Delete(ctx, row.Kind, row.ID, row.Version); err != nil {
				return err
			}
			removed++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}
