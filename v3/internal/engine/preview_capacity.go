package engine

import (
	"context"
	"errors"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func previewBusy(message string) error {
	return &Error{Code: "unavailable", Message: message, retryWithoutAttempt: true}
}
func retryPreviewLater(err error) bool {
	var service *Error
	return errors.As(err, &service) && service.retryWithoutAttempt
}

// Reserve room for owner work. One agent may retain three unexpired proposals;
// an owner at the installation limit may retire the oldest unapproved agent
// proposal, never an approved snapshot or another owner decision.
func previewCapacity(ctx context.Context, tx *store.Tx, jobID string, p auth.Principal, now time.Time) error {
	count, err := expireProposals(ctx, tx, jobID, now)
	if err != nil {
		return err
	}
	rows, err := tx.Scan(ctx, store.Query{Kind: "proposal", JobID: jobID, ExcludeStates: []string{"applied", "stale", "rejected"}, Limit: 100})
	if err != nil {
		return err
	}
	actorCount := 0
	var oldest *store.Record
	for _, row := range rows.Items {
		saved, err := store.Decode[proposalRecord](row)
		if err != nil {
			return err
		}
		if saved.ActorID == p.CredentialID {
			actorCount++
		}
		if saved.View.Status == "pending" && saved.ActorID != "management" && !saved.Scheduled {
			copy := row
			oldest = &copy // scan order is newest first
		}
	}
	if p.Role != "admin" && p.Role != "system" && actorCount >= 3 {
		return previewBusy("This credential has three outstanding previews for this job; finish or reject one first.")
	}
	if count < maxOutstandingProposals {
		return nil
	}
	if (p.Role != "admin" && p.Role != "system") || oldest == nil {
		return previewBusy("This job has ten outstanding previews; reject or finish one first.")
	}
	saved, err := store.Decode[proposalRecord](*oldest)
	if err != nil {
		return err
	}
	if err = dropPlan(ctx, tx, oldest.ID); err != nil {
		return err
	}
	saved.PlanDropped = true
	saved.View.Status, saved.View.StaleReason = "stale", "An owner preview replaced this unapproved agent preview."
	next, err := store.Encode("proposal", oldest.ID, saved)
	if err != nil {
		return err
	}
	next.JobID, next.State = jobID, "stale"
	_, err = tx.Put(ctx, next, oldest.Version)
	return err
}
