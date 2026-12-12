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

const schedulePoll = 5 * time.Second

type scheduleCursor struct {
	Revision int64
	Cursor   time.Time
	LastKey  string
}
type scheduleClaim struct {
	JobID                   string
	Revision                int64
	Due, CreatedAt, RetryAt time.Time
	Key, RequestID          string
	ProposalID, RunID       string
	Attempts                int
}

// scheduleLoop is independent of the transfer executor: one long download must
// never stop due-time accounting for other jobs. Nothing starts by import/New.
func (e *Engine) scheduleLoop(ctx context.Context) {
	ticker := time.NewTicker(schedulePoll)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		if err := e.scheduleTick(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
			slog.Error("schedule_tick_failed", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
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

func (e *Engine) scheduleTick(ctx context.Context, now time.Time) error {
	e.scheduleMu.Lock()
	defer e.scheduleMu.Unlock()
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
		if err = e.claimOccurrence(ctx, row.ID, now); err != nil {
			return err
		}
	}
	// A crash after committing a claim resumes this exact request, rather than
	// creating another occurrence. Provider planning stays outside the transaction.
	claims, err := e.State.Scan(ctx, store.Query{Kind: "schedule_claim", State: "pending", Limit: 100000})
	if err != nil {
		return err
	}
	for i := len(claims.Items) - 1; i >= 0; i-- {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		claim, err := store.Decode[scheduleClaim](claims.Items[i])
		if err != nil {
			return err
		}
		if now.Before(claim.RetryAt) {
			continue
		}
		if err = e.processScheduleClaim(ctx, claims.Items[i], claim, now); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) claimOccurrence(ctx context.Context, id string, now time.Time) error {
	return e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := tx.Get(ctx, "job", id)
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
		cursorRow, err := tx.Get(ctx, "schedule_cursor", id)
		cursor := scheduleCursor{Revision: job.View.Revision, Cursor: job.ScheduleAnchor}
		if err == nil {
			cursor, err = store.Decode[scheduleCursor](cursorRow)
			if err != nil {
				return err
			}
			if cursor.Revision != job.View.Revision {
				// An edit invalidates old authorization. Account from the edit instant;
				// retain the schedule anchor so a name/source edit does not shift intervals.
				cursor = scheduleCursor{Revision: job.View.Revision, Cursor: job.View.UpdatedAt}
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if now.Before(cursor.Cursor) {
			return nil
		} // clock rollback never rewinds a cursor
		decision, err := schedule.Decide(job.View.Schedule, job.ScheduleAnchor, cursor.Cursor, now, cursor.LastKey, 2*schedulePoll)
		if err != nil {
			return err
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
				// One current owner-review request is sufficient; do not flood Inbox
				// with another preview each minute while a person is away.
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
		next, err := store.Encode("schedule_cursor", id, cursor)
		if err != nil {
			return err
		}
		next.JobID = id
		_, err = tx.Put(ctx, next, cursorRow.Version)
		return err
	})
}

func (e *Engine) processScheduleClaim(ctx context.Context, row store.Record, claim scheduleClaim, now time.Time) error {
	if err := e.scheduleAllowed(ctx, claim.JobID, claim.Revision); err != nil {
		// Pause preserves a pending claim; a revision/owner change retires it.
		var failure *Error
		if errors.As(err, &failure) {
			if failure.Code == "unavailable" {
				return nil
			}
			return e.saveScheduleClaim(ctx, row, claim, "retired", false, nil)
		}
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	p := e.Auth.Scheduler(claim.JobID)
	proposal, err := e.Preview(bounded, p, claim.JobID, model.PreviewRequest{ExpectedRevision: claim.Revision, RequestID: claim.RequestID})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		claim.ProposalID = proposal.ID
		jobRow, readErr := e.State.Get(ctx, "job", claim.JobID)
		if readErr != nil {
			return readErr
		}
		job, readErr := store.Decode[jobRecord](jobRow)
		if readErr != nil {
			return readErr
		}
		if job.View.Authority != "autonomous" {
			return e.saveScheduleClaim(ctx, row, claim, "awaiting_approval", false, nil)
		}
		var run model.Run
		run, err = e.ApplyProposal(bounded, p, proposal.ID)
		if err == nil {
			claim.RunID = run.ID
			return e.saveScheduleClaim(ctx, row, claim, "applied", false, nil)
		}
	}
	claim.Attempts++
	if isNeedsLogin(err) || claim.Attempts >= 3 || now.Sub(claim.CreatedAt) > 30*time.Minute {
		return e.saveScheduleClaim(ctx, row, claim, "failed", true, err)
	}
	claim.RetryAt = now.Add(30 * time.Second)
	return e.saveScheduleClaim(ctx, row, claim, "pending", false, nil)
}

func (e *Engine) saveScheduleClaim(ctx context.Context, row store.Record, claim scheduleClaim, state string, recordFailure bool, cause error) error {
	var failedRun model.Run
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		current, err := tx.Get(ctx, "schedule_claim", row.ID)
		if err != nil {
			return err
		}
		if current.Version != row.Version {
			return store.ErrConflict
		}
		if recordFailure {
			jobRow, err := tx.Get(ctx, "job", claim.JobID)
			if err != nil {
				return err
			}
			job, err := store.Decode[jobRecord](jobRow)
			if err != nil {
				return err
			}
			now := time.Now().UTC()
			runState := "failed"
			if isNeedsLogin(cause) {
				runState = "needs_login"
			}
			failedRun = model.Run{ID: model.RequestKey("schedule_failure", row.ID), JobID: claim.JobID, JobName: job.View.Name, Revision: claim.Revision, Trigger: "schedule", State: runState, CreatedAt: claim.CreatedAt, FinishedAt: &now, Error: safeMessage(cause), Warnings: []string{}}
			r, err := store.Encode("run", failedRun.ID, runRecord{View: failedRun})
			if err != nil {
				return err
			}
			r.JobID, r.State = claim.JobID, runState
			if _, err = tx.Put(ctx, r, 0); err != nil {
				return err
			}
			claim.RunID = failedRun.ID
		}
		next, err := store.Encode("schedule_claim", row.ID, claim)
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
