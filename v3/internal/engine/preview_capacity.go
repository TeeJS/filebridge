package engine

import (
	"context"
	"errors"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

const (
	// previewLife is how long a preview waits for the owner's decision.
	previewLife = 7 * 24 * time.Hour
	// ownerAttention is how long the owner, who asked for a preview, is taken to be busy
	// with it. Until then it holds back the job's schedule; after that it only waits,
	// and the owner's next preview of the job replaces it.
	ownerAttention = 30 * time.Minute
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
// proposal, never an approved snapshot or another owner decision. An owner's own
// undecided previews from a while ago make way for the new one.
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
		if p.Role == "admin" && saved.View.Status == "pending" && saved.ActorID == "management" && !saved.Scheduled && now.Sub(saved.View.CreatedAt) >= ownerAttention {
			if err = retirePreview(ctx, tx, row, saved, "A newer preview replaced this one."); err != nil {
				return err
			}
			count--
			continue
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
	return retirePreview(ctx, tx, *oldest, saved, "An owner preview replaced this unapproved agent preview.")
}

func retirePreview(ctx context.Context, tx *store.Tx, row store.Record, saved proposalRecord, reason string) error {
	if err := dropPlan(ctx, tx, row.ID); err != nil {
		return err
	}
	saved.PlanDropped = true
	saved.View.Status, saved.View.StaleReason = "stale", reason
	next, err := store.Encode("proposal", row.ID, saved)
	if err != nil {
		return err
	}
	next.JobID, next.State = row.JobID, "stale"
	_, err = tx.Put(ctx, next, row.Version)
	return err
}
