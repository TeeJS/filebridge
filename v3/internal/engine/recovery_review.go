package engine

import (
	"context"
	"errors"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

type recoveryReviewAudit struct {
	View            model.RecoveryReview
	Intent          transfer.Intent
	ExpectedVersion int64
	CredentialID    string
}

// ReviewRecovery acknowledges an owner's completed offline review. No root,
// destination, writer or provider is consulted. In particular it never releases
// an unavailable-root latch or authorizes a new run.
func (e *Engine) ReviewRecovery(ctx context.Context, p auth.Principal, id string, expected int64, confirmed bool) (model.RecoveryReview, error) {
	var view model.RecoveryReview
	if err := e.admin(ctx, p); err != nil {
		return view, err
	}
	if expected < 1 || !confirmed {
		return view, fail("validation", "Confirm that the recovery files were reviewed and send the displayed record version.")
	}
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		owner, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if owner.Role != "admin" {
			return auth.ErrForbidden
		}
		row, err := tx.Get(ctx, "intent", id)
		if err != nil {
			return err
		}
		if row.State == "reviewed" {
			auditRow, err := tx.Get(ctx, "recovery_review", id)
			if err != nil {
				return err
			}
			audit, err := store.Decode[recoveryReviewAudit](auditRow)
			if err != nil {
				return err
			}
			if audit.ExpectedVersion != expected {
				return store.ErrConflict
			}
			view = audit.View
			return nil
		}
		if row.State != "needs_review" || row.Version != expected {
			return store.ErrConflict
		}
		intent, err := store.Decode[transfer.Intent](row)
		if err != nil {
			return err
		}
		if _, err = intent.RecoveryArtifactPaths(); err != nil || intent.ID != id || intent.State != "needs_review" {
			return fail("unavailable", "The recovery record could not be validated; preserve the state and review it offline.")
		}
		run, err := tx.Get(ctx, "run", intent.RunID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil && (run.State == "queued" || run.State == "running") {
			return fail("revision_conflict", "Cancel or finish the owning run before recording its recovery review.")
		}
		view = model.RecoveryReview{ID: id, ReviewedAt: time.Now().UTC(), ReviewedBy: owner.Name}
		audit, err := store.Encode("recovery_review", id, recoveryReviewAudit{View: view, Intent: intent, ExpectedVersion: expected, CredentialID: owner.CredentialID})
		if err != nil {
			return err
		}
		audit.JobID, audit.State = intent.RunID, "reviewed"
		if _, err = tx.Put(ctx, audit, 0); err != nil {
			return err
		}
		intent.State, intent.UpdatedAt = "reviewed", view.ReviewedAt
		next, err := store.Encode("intent", id, intent)
		if err != nil {
			return err
		}
		next.JobID, next.State = row.JobID, "reviewed"
		_, err = tx.Put(ctx, next, row.Version)
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "recovery", ID: id})
	}
	return view, err
}
