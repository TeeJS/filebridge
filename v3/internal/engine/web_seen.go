package engine

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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
		if err = noActiveRuns(ctx, tx, jobID, "Cancel or finish active work before forgetting fetched items."); err != nil {
			return err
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
		if err = reopenCollections(ctx, tx, scope); err != nil {
			return err
		}
		stale, err := staleWebPreviews(ctx, tx, jobID)
		if err != nil {
			return err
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

// noActiveRuns refuses a history change while the job has queued or running work.
func noActiveRuns(ctx context.Context, tx *store.Tx, jobID, message string) error {
	for _, state := range []string{"queued", "running"} {
		runs, err := tx.Scan(ctx, store.Query{Kind: "run", JobID: jobID, State: state, Limit: 1})
		if err != nil {
			return err
		}
		if runs.Total > 0 {
			return fail("revision_conflict", message)
		}
	}
	return nil
}

// staleWebPreviews marks the job's outstanding previews stale after its
// fetched-item history changed, and returns how many it marked.
func staleWebPreviews(ctx context.Context, tx *store.Tx, jobID string) (int, error) {
	stale := 0
	for _, status := range []string{"pending", "approved"} {
		rows, err := tx.Scan(ctx, store.Query{Kind: "proposal", JobID: jobID, State: status, Limit: 100000})
		if err != nil {
			return 0, err
		}
		if rows.Total > len(rows.Items) {
			return 0, fail("unavailable", "The outstanding preview index exceeds the supported review limit; nothing was changed.")
		}
		for _, row := range rows.Items {
			proposal, err := store.Decode[proposalRecord](row)
			if err != nil {
				return 0, err
			}
			if err = dropPlan(ctx, tx, row.ID); err != nil {
				return 0, err
			}
			proposal.PlanDropped, proposal.View.Status = true, "stale"
			proposal.View.StaleReason = "Fetched-item history changed; create a fresh preview."
			next, err := store.Encode("proposal", row.ID, proposal)
			if err != nil {
				return 0, err
			}
			next.JobID, next.State = row.JobID, "stale"
			if _, err = tx.Put(ctx, next, row.Version); err != nil {
				return 0, err
			}
			stale++
		}
	}
	return stale, nil
}

// ImportedRunID marks fetched-item records that came from a FileBridge 2.0
// seen-ledger rather than from a 3.0 run.
const ImportedRunID = "imported-v2"

// maxSeenItems matches the preview's limit on the retained seen index.
const maxSeenItems = 10000

type ImportedSeenItem struct {
	ItemID string     `json:"itemId"`
	At     *time.Time `json:"at,omitempty"`
}
type ImportWebSeenInput struct {
	ExpectedRevision int64              `json:"expectedRevision"`
	Scope            string             `json:"scope"`
	Items            []ImportedSeenItem `json:"items"`
}

// importedItemID turns a 2.0 ledger key (a URL path) into the identity the 3.0
// worker reports for the same page, or "" when the key cannot be one.
func importedItemID(raw string) string {
	id := strings.TrimSpace(raw)
	if len(id) > 1 {
		id = strings.TrimRight(id, "/")
		if id == "" {
			id = "/"
		}
	}
	if !strings.HasPrefix(id, "/") || len(id) > 2048 || !utf8.ValidString(id) || strings.ContainsAny(id, " ?#\\") {
		return ""
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.IsSpace(r) {
			return ""
		}
	}
	return id
}

// ImportWebSeen marks items from a FileBridge 2.0 seen-ledger as already fetched
// for the job's current configuration, so 3.0 does not download them again. It
// changes no files and starts no download. Items already fetched are left alone,
// so importing the same ledger twice changes nothing.
func (e *Engine) ImportWebSeen(ctx context.Context, p auth.Principal, jobID string, input ImportWebSeenInput) (model.WebSeenImport, error) {
	var view model.WebSeenImport
	if err := e.admin(ctx, p); err != nil {
		return view, err
	}
	if input.ExpectedRevision < 1 || input.Scope == "" || len(input.Items) < 1 || len(input.Items) > maxSeenItems {
		return view, fail("validation", "Import 1 to 10,000 items with the displayed configuration and revision.")
	}
	release, err := e.beginPreview(jobID, p)
	if err != nil {
		return view, err
	}
	defer release()
	now := time.Now().UTC()
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		view = model.WebSeenImport{}
		owner, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if owner.Role != "admin" {
			return auth.ErrForbidden
		}
		job, scope, err := webSeenContext(ctx, tx, jobID)
		if err != nil {
			return err
		}
		if job.View.Revision != input.ExpectedRevision || scope != input.Scope {
			return store.ErrConflict
		}
		if err = noActiveRuns(ctx, tx, jobID, "Cancel or finish active work before importing fetched items."); err != nil {
			return err
		}
		existing, err := tx.Scan(ctx, store.Query{Kind: "web_seen", JobID: scope, State: "complete", Limit: 1})
		if err != nil {
			return err
		}
		total := existing.Total
		done := map[string]bool{}
		for _, item := range input.Items {
			itemID := importedItemID(item.ItemID)
			if itemID == "" {
				view.Skipped++
				continue
			}
			if done[itemID] {
				continue
			}
			done[itemID] = true
			id := model.RequestKey(scope, itemID)
			old, err := tx.Get(ctx, "web_seen", id)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if err == nil && old.State == "complete" {
				view.AlreadyFetched++
				continue
			}
			if total >= maxSeenItems {
				return fail("validation", "This job would remember more than 10,000 fetched items, which previews cannot handle; nothing was imported.")
			}
			at := now
			if item.At != nil && !item.At.IsZero() && item.At.Before(now) {
				at = item.At.UTC()
			}
			next, err := store.Encode("web_seen", id, webSeen{ItemID: itemID, IssuePeriod: at.Format("2006-01"), RunID: ImportedRunID, CompletedAt: at})
			if err != nil {
				return err
			}
			next.JobID, next.State = scope, "complete"
			if _, err = tx.Put(ctx, next, old.Version); err != nil {
				return err
			}
			total++
			view.Imported++
		}
		if view.Imported > 0 {
			if view.StalePreviews, err = staleWebPreviews(ctx, tx, jobID); err != nil {
				return err
			}
		}
		view.JobID, view.At, view.By = jobID, now, owner.Name
		return nil
	})
	if err == nil && view.Imported > 0 {
		e.Events.Publish(events.Change{Kind: "job", ID: jobID, JobID: jobID})
	}
	return view, err
}
