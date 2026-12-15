package engine

import (
	"context"
	"errors"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// A plan is written once, under its proposal's ID, and never rewritten. Proposal
// and run rows stay small and carry only what listing and bookkeeping need, so
// recording a file result or listing history never touches a plan.
const planKind = "plan"

// maxOutstandingProposals bounds unexpired, undecided previews per job.
const maxOutstandingProposals = 10

const expiredPreview = "The preview expired; create a new one."

type recordGetter interface {
	Get(context.Context, string, string) (store.Record, error)
}
type executionPlan struct {
	drive.Plan
	Web *webPlan `json:"web,omitempty"`
}

func planRecord(id, jobID string, plan drive.Plan, web ...*webPlan) (store.Record, error) {
	value := executionPlan{Plan: plan}
	if len(web) > 0 {
		value.Web = web[0]
	}
	r, err := store.Encode(planKind, id, value)
	r.JobID = jobID
	r.State = "stored"
	return r, err
}

func loadPlan(ctx context.Context, from recordGetter, id string) (executionPlan, error) {
	r, err := from.Get(ctx, planKind, id)
	if err != nil {
		return executionPlan{}, err
	}
	return store.Decode[executionPlan](r)
}

// dropPlan removes a plan that can no longer be applied. A missing plan is not an error.
func dropPlan(ctx context.Context, tx *store.Tx, id string) error {
	r, err := tx.Get(ctx, planKind, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return tx.Delete(ctx, planKind, id, r.Version)
}

// sameDraft compares stored job forms. Defaults normalizes optional lists before
// storage; a plain run therefore preserves the configuration revision.
func sameDraft(a, b model.JobDraft) bool {
	return inputHash(a) == inputHash(b)
}

// withinAutonomy reports whether a previewed draft is covered by the owner's "may
// proceed without approval" setting: the job as saved, or a Google Drive or OneDrive job
// with only a new folder link or issue month. That is the monthly update an agent does on its own.
func withinAutonomy(job, previewed model.JobDraft) bool {
	if job.Authority != "autonomous" {
		return false
	}
	if job.Provider != "web" {
		job.IssueMonth = previewed.IssueMonth
	}
	if agentMayLink(job.Provider) {
		job.SourceURL = previewed.SourceURL
	}
	return sameDraft(job, previewed)
}

// effectiveProposal reports an undecided or approved proposal past its expiry as stale,
// whether or not the stored row has been updated yet.
func effectiveProposal(view model.Proposal, now time.Time) model.Proposal {
	if (view.Status == "pending" || view.Status == "approved") && !now.Before(view.ExpiresAt) {
		view.Status = "stale"
		view.StaleReason = expiredPreview
	}
	return view
}

// expireProposals marks one job's expired previews stale, removes their plans, and
// returns how many unexpired previews are still waiting for a decision or a run.
func expireProposals(ctx context.Context, tx *store.Tx, jobID string, now time.Time) (int, error) {
	rows, err := tx.Scan(ctx, store.Query{Kind: "proposal", JobID: jobID, ExcludeStates: []string{"applied", "stale", "rejected"}, Limit: 100000})
	if err != nil {
		return 0, err
	}
	outstanding := 0
	for _, r := range rows.Items {
		saved, err := store.Decode[proposalRecord](r)
		if err != nil {
			return 0, err
		}
		if now.Before(saved.View.ExpiresAt) {
			outstanding++
			continue
		}
		if err = dropPlan(ctx, tx, saved.View.ID); err != nil {
			return 0, err
		}
		saved.PlanDropped = true
		saved.View.Status = "stale"
		saved.View.StaleReason = expiredPreview
		next, err := store.Encode("proposal", r.ID, saved)
		if err != nil {
			return 0, err
		}
		next.JobID = r.JobID
		next.State = "stale"
		if _, err = tx.Put(ctx, next, r.Version); err != nil {
			return 0, err
		}
	}
	return outstanding, nil
}
