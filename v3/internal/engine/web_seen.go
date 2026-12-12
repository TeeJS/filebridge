package engine

import (
	"context"
	"errors"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

type SeenEntryVersion struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
}
type ForgetWebSeenInput struct {
	ExpectedRevision int64              `json:"expectedRevision"`
	Scope            string             `json:"scope"`
	Entries          []SeenEntryVersion `json:"entries"`
	RequestID        string             `json:"requestId"`
	ConfirmForget    bool               `json:"confirmForget"`
}
type webSeenForgetAudit struct {
	View                      model.WebSeenForget
	Scope, Hash, CredentialID string
	Entries                   []model.WebSeenItem
}

func webSeenContext(ctx context.Context, from recordGetter, jobID string) (jobRecord, string, error) {
	row, err := from.Get(ctx, "job", jobID)
	if err != nil {
		return jobRecord{}, "", err
	}
	job, err := store.Decode[jobRecord](row)
	if err != nil {
		return job, "", err
	}
	if row.State == "deleted" || job.View.ID != jobID {
		return job, "", store.ErrNotFound
	}
	if job.View.Provider != "web" || job.View.Web == nil {
		return job, "", fail("validation", "Fetched-item history is available for web jobs only.")
	}
	ruleRow, err := from.Get(ctx, "rule", job.View.Web.RuleID)
	if err != nil {
		return job, "", err
	}
	rule, err := store.Decode[ruleRecord](ruleRow)
	if err != nil {
		return job, "", err
	}
	if ruleRow.State != "valid" || !rule.View.Valid || rule.Hash == "" || rule.Hash != inputHash(rule.Definition) {
		return job, "", fail("unavailable", "The site rule is invalid; review it in Settings.")
	}
	return job, webScope(jobID, job.View.JobDraft, rule.Definition), nil
}

func seenItem(row store.Record, scope string) (model.WebSeenItem, error) {
	value, err := store.Decode[webSeen](row)
	if err != nil {
		return model.WebSeenItem{}, err
	}
	if row.State != "complete" || row.JobID != scope || row.ID != model.RequestKey(scope, value.ItemID) || value.ItemID == "" || value.RunID == "" || value.CompletedAt.IsZero() {
		return model.WebSeenItem{}, fail("unavailable", "A fetched-item record could not be validated; no entries were removed.")
	}
	return model.WebSeenItem{ID: row.ID, Version: row.Version, ItemID: value.ItemID, IssuePeriod: value.IssuePeriod, RunID: value.RunID, CompletedAt: value.CompletedAt}, nil
}

// ListWebSeen reads only the job's current source/destination/filter context.
// Older contexts remain retained and are selected again if configuration returns.
func (e *Engine) ListWebSeen(ctx context.Context, p auth.Principal, jobID string, offset, limit int) (model.WebSeenPage, error) {
	var result model.WebSeenPage
	if err := e.admin(ctx, p); err != nil {
		return result, err
	}
	job, scope, err := webSeenContext(ctx, e.State, jobID)
	if err != nil {
		return result, err
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "web_seen", JobID: scope, State: "complete", Offset: offset, Limit: limit})
	if err != nil {
		return result, err
	}
	items := []model.WebSeenItem{}
	for _, row := range rows.Items {
		item, err := seenItem(row, scope)
		if err != nil {
			return result, err
		}
		items = append(items, item)
	}
	return model.WebSeenPage{Page: model.Page[model.WebSeenItem]{Items: items, Total: rows.Total, Offset: offset, Limit: limit}, JobID: jobID, JobRevision: job.View.Revision, Scope: scope}, nil
}

func forgottenReceipt(row store.Record, hash string) (model.WebSeenForget, error) {
	audit, err := store.Decode[webSeenForgetAudit](row)
	if err != nil {
		return model.WebSeenForget{}, err
	}
	if audit.Hash != hash {
		return model.WebSeenForget{}, store.ErrConflict
	}
	return audit.View, nil
}

// ForgetWebSeen retires selected bookkeeping entries, never destination bytes.
// It cannot run beside planning/queued/running work and invalidates old previews
// atomically. A future fresh preview follows the job's existing authority policy.
func (e *Engine) ForgetWebSeen(ctx context.Context, p auth.Principal, jobID string, input ForgetWebSeenInput) (model.WebSeenForget, error) {
	var view model.WebSeenForget
	if err := e.admin(ctx, p); err != nil {
		return view, err
	}
	if input.ExpectedRevision < 1 || input.Scope == "" || !input.ConfirmForget || !requestPattern.MatchString(input.RequestID) || len(input.Entries) < 1 || len(input.Entries) > 50 {
		return view, fail("validation", "Confirm forgetting 1 to 50 selected items with the displayed context, revision and a stable request ID.")
	}
	unique := map[string]bool{}
	for _, entry := range input.Entries {
		if entry.ID == "" || entry.Version < 1 || unique[entry.ID] {
			return view, fail("validation", "Select distinct fetched items with their displayed versions.")
		}
		unique[entry.ID] = true
	}
	id, hash := model.RequestKey(jobID, input.RequestID), inputHash(input)
	if prior, err := e.State.Get(ctx, "web_seen_forget", id); err == nil {
		return forgottenReceipt(prior, hash)
	} else if !errors.Is(err, store.ErrNotFound) {
		return view, err
	}
	release, err := e.beginPreview(jobID, p)
	if err != nil {
		return view, err
	}
	defer release()
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		owner, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if owner.Role != "admin" {
			return auth.ErrForbidden
		}
		if prior, err := tx.Get(ctx, "web_seen_forget", id); err == nil {
			view, err = forgottenReceipt(prior, hash)
			return err
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		job, scope, err := webSeenContext(ctx, tx, jobID)
		if err != nil {
			return err
		}
		if job.View.Revision != input.ExpectedRevision || scope != input.Scope {
			return store.ErrConflict
		}
		for _, state := range []string{"queued", "running"} {
			runs, err := tx.Scan(ctx, store.Query{Kind: "run", JobID: jobID, State: state, Limit: 1})
			if err != nil {
				return err
			}
			if runs.Total > 0 {
				return fail("revision_conflict", "Cancel or finish active work before forgetting fetched items.")
			}
		}
		entries := []model.WebSeenItem{}
		for _, selected := range input.Entries {
			row, err := tx.Get(ctx, "web_seen", selected.ID)
			if err != nil {
				return err
			}
			if row.Version != selected.Version || row.JobID != scope {
				return store.ErrConflict
			}
			item, err := seenItem(row, scope)
			if err != nil {
				return err
			}
			entries = append(entries, item)
			// Retain a tombstone so a later completion of the same item advances
			// this version instead of recreating version 1 (stale-selection ABA).
			row.State = "forgotten"
			if _, err = tx.Put(ctx, row, row.Version); err != nil {
				return err
			}
		}
		stale := 0
		for _, status := range []string{"pending", "approved"} {
			rows, err := tx.Scan(ctx, store.Query{Kind: "proposal", JobID: jobID, State: status, Limit: 100000})
			if err != nil {
				return err
			}
			if rows.Total > len(rows.Items) {
				return fail("unavailable", "The outstanding preview index exceeds the supported review limit; no entries were removed.")
			}
			for _, row := range rows.Items {
				proposal, err := store.Decode[proposalRecord](row)
				if err != nil {
					return err
				}
				if err = dropPlan(ctx, tx, row.ID); err != nil {
					return err
				}
				proposal.PlanDropped, proposal.View.Status = true, "stale"
				proposal.View.StaleReason = "Fetched-item history changed; create a fresh preview."
				next, err := store.Encode("proposal", row.ID, proposal)
				if err != nil {
					return err
				}
				next.JobID, next.State = row.JobID, "stale"
				if _, err = tx.Put(ctx, next, row.Version); err != nil {
					return err
				}
				stale++
			}
		}
		view = model.WebSeenForget{JobID: jobID, Forgotten: len(entries), StalePreviews: stale, At: time.Now().UTC(), By: owner.Name}
		audit, err := store.Encode("web_seen_forget", id, webSeenForgetAudit{View: view, Scope: scope, Hash: hash, CredentialID: owner.CredentialID, Entries: entries})
		if err != nil {
			return err
		}
		audit.JobID, audit.State = jobID, "forgotten"
		_, err = tx.Put(ctx, audit, 0)
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "job", ID: jobID, JobID: jobID})
	}
	return view, err
}
