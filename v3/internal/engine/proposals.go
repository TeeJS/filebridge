package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/netguard"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

// proposalRecord is the small, mutable row. The plan itself is a separate immutable
// record under the same ID (see plans.go). View.Preview.ID equals View.ID, so a
// preview is looked up directly.
type proposalRecord struct {
	View               model.Proposal
	Job                model.JobDraft
	ActorID, InputHash string
	RunDate            time.Time
	Scheduled          bool
	RuleID, RuleHash   string
	RootBinding        transfer.RootBinding
	// PlanFiles and PlanErrors are the plan's copy and error counts.
	PlanFiles, PlanErrors int
	// PlanDropped is set once the plan was removed because it can no longer be applied.
	PlanDropped bool
	// Overrides is true when the previewed draft differs from the job it was made for
	// in a way the job's own policy does not already allow.
	Overrides bool
	// Who approved or rejected, and when.
	DecidedBy, DeciderID string
	DecidedAt            *time.Time
}

var requestPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{8,200}$`)

func inputHash(value any) string {
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func (e *Engine) driveSource() drive.Source {
	if e.Options.DriveSource != nil {
		return e.Options.DriveSource
	}
	return &drive.Client{HTTP: netguard.NewClient(netguard.Policy{Hosts: []string{"www.googleapis.com", "drive.usercontent.google.com"}, ServiceSuffixes: []string{"googleusercontent.com"}}), Token: e.GoogleAccessToken, ForceToken: e.ForceGoogleAccessToken}
}

func (e *Engine) Preview(ctx context.Context, p auth.Principal, jobID string, input model.PreviewRequest) (model.Proposal, error) {
	return e.preview(ctx, p, jobID, input, "jobs:propose")
}

// planPreview reads the source and works out what a run would do.
func (e *Engine) planPreview(ctx context.Context, p auth.Principal, jobID, scope string, draft model.JobDraft, root *os.Root, runDate time.Time) (drive.Plan, *webPlan, error) {
	if draft.Provider != "web" {
		folderID, key, err := folderStart(draft)
		if err != nil {
			return drive.Plan{}, nil, err
		}
		if draft, err = withFilterGroups(ctx, e.State, draft); err != nil {
			return drive.Plan{}, nil, err
		}
		planned, err := drive.PlanDrive(e.driveProgress(ctx, jobID), e.folderSource(draft.Provider), root, draft, folderID, key, runDate)
		return planned, nil, err
	}
	if err := e.claimWebPreview(ctx, p, jobID, scope); err != nil {
		return drive.Plan{}, nil, err
	}
	return e.previewWeb(ctx, jobID, draft, runDate)
}
func (e *Engine) preview(ctx context.Context, p auth.Principal, jobID string, input model.PreviewRequest, scope string) (model.Proposal, error) {
	if err := e.require(ctx, p, scope, jobID); err != nil {
		return model.Proposal{}, err
	}
	if !requestPattern.MatchString(input.RequestID) {
		return model.Proposal{}, validation(map[string]string{"requestId": "Use a stable request ID of 8 to 200 letters, digits or ._:- characters."})
	}
	key := model.RequestKey(jobID, input.RequestID)
	hash := inputHash(input)
	if old, err := e.State.ByRequest(ctx, "proposal", key); err == nil {
		saved, err := store.Decode[proposalRecord](old)
		if err != nil {
			return model.Proposal{}, err
		}
		if saved.InputHash != hash || saved.ActorID != p.CredentialID {
			return model.Proposal{}, fail("revision_conflict", "This request ID was already used for a different request.")
		}
		return e.proposalView(p, effectiveProposal(saved.View, time.Now()), saved.Overrides), nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return model.Proposal{}, err
	}
	place, err := e.previewPlace(ctx, jobID, p)
	if err != nil {
		return model.Proposal{}, err
	}
	defer place.leave()
	// The limit counts from here, so waiting in line uses none of it.
	working, stop := context.WithTimeout(place.ctx, e.PreviewLimit())
	defer stop()
	proposal, err := e.previewNow(working, p, jobID, input, scope, key, hash)
	if err != nil {
		return proposal, place.explain(err)
	}
	return proposal, nil
}

// previewNow makes the preview once it has its place.
func (e *Engine) previewNow(ctx context.Context, p auth.Principal, jobID string, input model.PreviewRequest, scope, key, hash string) (model.Proposal, error) {
	if err := e.State.Update(ctx, func(tx *store.Tx) error {
		return previewCapacity(ctx, tx, jobID, p, time.Now())
	}); err != nil {
		return model.Proposal{}, err
	}
	r, err := e.State.Get(ctx, "job", jobID)
	if err != nil {
		return model.Proposal{}, err
	}
	if r.State == "deleted" {
		return model.Proposal{}, store.ErrNotFound
	}
	job, err := store.Decode[jobRecord](r)
	if err != nil {
		return model.Proposal{}, err
	}
	if job.View.Revision != input.ExpectedRevision {
		return model.Proposal{}, store.ErrConflict
	}
	if p.Role != "admin" && !job.View.Enabled {
		return model.Proposal{}, auth.ErrForbidden
	}
	if p.Role == "system" {
		if err = e.scheduleAllowed(ctx, jobID, input.ExpectedRevision); err != nil {
			return model.Proposal{}, err
		}
	}
	draft := job.View.JobDraft
	if p.Role != "admin" && draft.Provider == "web" && input.SourceURL != nil && *input.SourceURL != draft.SourceURL {
		return model.Proposal{}, auth.ErrForbidden
	}
	if input.SourceURL != nil {
		draft.SourceURL = *input.SourceURL
	}
	if input.IssueMonth != nil {
		draft.IssueMonth = *input.IssueMonth
	}
	if input.RelativeDestination != nil {
		folder := model.CleanFolder(*input.RelativeDestination)
		if p.Role != "admin" && folder != draft.RelativeDestination {
			return model.Proposal{}, auth.ErrForbidden
		}
		draft.RelativeDestination = folder
	}
	if fields := draft.Validate(e.rootViews()); len(fields) > 0 {
		return model.Proposal{}, validation(fields)
	}
	root, _, binding, err := e.rootWithBinding(draft.DestinationRootID, nil)
	if err != nil {
		return model.Proposal{}, err
	}
	now := time.Now().UTC()
	runDate := now
	if zone, err := time.LoadLocation(draft.Schedule.TimeZone); err == nil {
		runDate = now.In(zone)
	}
	planCtx, settle, endActivity := e.startPreviewActivity(ctx, jobID, job.View.Name, p.Role == "system")
	defer endActivity()
	planned, web, err := e.planPreview(planCtx, p, jobID, scope, draft, root, runDate)
	if err = settle(err); err != nil {
		return model.Proposal{}, err
	}
	now = time.Now().UTC() // planning can take long; the time to approve starts once it is ready
	if _, _, _, err = e.rootWithBinding(draft.DestinationRootID, &binding); err != nil {
		return model.Proposal{}, err
	}
	id := model.ID()
	counts := planned.Counts()
	if web != nil && len(web.Items) > 0 {
		counts.Files, counts.Bytes = nil, nil
	}
	preview := model.Preview{ID: id, JobID: jobID, Revision: job.View.Revision, CreatedAt: now, Counts: counts, Actions: page(planned.Actions, 0, 50), Issues: planned.Issues()}
	view := model.Proposal{ID: id, JobID: jobID, ExpectedRevision: job.View.Revision, Proposer: p.Name, CreatedAt: now, ExpiresAt: now.Add(30 * time.Minute), Status: "pending", SourceURL: draft.SourceURL, PreviousSourceURL: job.View.SourceURL, IssueMonth: draft.IssueMonth, ResolvedDestination: planned.Destination, RequestID: input.RequestID, Preview: preview}
	if p.Role == "system" || (p.Role != "admin" && job.View.Authority != "autonomous") {
		// Nobody is at the screen when a schedule or an agent asks; give the owner a week.
		view.ExpiresAt = now.Add(7 * 24 * time.Hour)
	}
	saved := proposalRecord{View: view, Job: draft, ActorID: p.CredentialID, InputHash: hash, RunDate: runDate, Scheduled: p.Role == "system", PlanFiles: len(planned.Copies), PlanErrors: len(planned.Errors), Overrides: !sameDraft(draft, job.View.JobDraft) && !withinAutonomy(job.View.JobDraft, draft)}
	saved.RootBinding = binding
	if web != nil {
		saved.RuleID, saved.RuleHash = web.Rule.ID, web.RuleHash
	}
	record, err := store.Encode("proposal", view.ID, saved)
	if err != nil {
		return model.Proposal{}, err
	}
	stored, err := planRecord(view.ID, jobID, planned, web)
	if err != nil {
		return model.Proposal{}, err
	}
	record.JobID = jobID
	record.RequestKey = key
	record.State = view.Status
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		current, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if !current.Can(scope, jobID) {
			return auth.ErrForbidden
		}
		latest, err := tx.Get(ctx, "job", jobID)
		if err != nil {
			return err
		}
		latestJob, err := store.Decode[jobRecord](latest)
		if err != nil {
			return err
		}
		if latest.State == "deleted" || latestJob.View.Revision != input.ExpectedRevision {
			return store.ErrConflict
		}
		if p.Role == "system" {
			if err = e.scheduleAllowedTx(ctx, tx, jobID, input.ExpectedRevision, true); err != nil {
				return err
			}
		}
		if err = ruleCurrent(ctx, tx, saved.RuleID, saved.RuleHash); err != nil {
			return err
		}
		if err = rootCurrent(ctx, tx, e.InstanceID, saved.Job.DestinationRootID, saved.RootBinding); err != nil {
			return err
		}
		// A retried request must get its original answer, not a "too many" refusal.
		if _, err = tx.ByRequest(ctx, "proposal", key); err == nil {
			return store.ErrDuplicateRequest
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err = previewCapacity(ctx, tx, jobID, p, now); err != nil {
			return err
		}
		if p.Role != "admin" && !latestJob.View.Enabled {
			return auth.ErrForbidden
		}
		if _, err = tx.Put(ctx, stored, 0); err != nil {
			return err
		}
		if _, err = tx.Put(ctx, record, 0); err != nil {
			return err
		}
		if view.Status == "pending" && (draft.Authority != "autonomous" || saved.Overrides) {
			return e.enqueueNotification(ctx, tx, notificationEvent{ID: model.RequestKey("approval_required", view.ID), Kind: "approval_required", JobID: jobID, ProposalID: view.ID, Message: "A job preview needs approval. Check Inbox."})
		}
		return nil
	})
	if errors.Is(err, store.ErrDuplicateRequest) {
		old, readErr := e.State.ByRequest(ctx, "proposal", key)
		if readErr != nil {
			return model.Proposal{}, readErr
		}
		other, readErr := store.Decode[proposalRecord](old)
		if readErr != nil {
			return model.Proposal{}, readErr
		}
		if other.InputHash != hash || other.ActorID != p.CredentialID {
			return model.Proposal{}, store.ErrConflict
		}
		return e.proposalView(p, effectiveProposal(other.View, time.Now()), other.Overrides), nil
	}
	if err != nil {
		return model.Proposal{}, err
	}
	e.Events.Publish(events.Change{Kind: "proposal", ID: view.ID, JobID: jobID})
	return e.proposalView(p, view, saved.Overrides), nil
}
func (e *Engine) proposalView(p auth.Principal, value model.Proposal, overrides bool) model.Proposal {
	if p.Role != "admin" {
		value.SourceURL = model.RedactURL(value.SourceURL)
		value.PreviousSourceURL = model.RedactURL(value.PreviousSourceURL)
		if overrides && value.Status != "approved" && value.Status != "applied" {
			value.ResolvedDestination = "Available after owner approval"
			value.Preview.Actions.Items = []model.PreviewAction{}
			value.Preview.Issues = []model.Issue{{Code: "approval_required", Message: "Item details are available after owner approval."}}
		}
	}
	return value
}
func (e *Engine) ListProposals(ctx context.Context, p auth.Principal, jobID, status string, offset, limit int) (model.Page[model.Proposal], error) {
	if err := e.requireList(ctx, p, "proposals:read", jobID); err != nil {
		return model.Page[model.Proposal]{}, err
	}
	// Expiry is decided at read time, so a stored "pending" or "approved" row may really
	// be stale. Those three statuses are therefore filtered after reading, not in the store.
	query := store.Query{Kind: "proposal", JobID: jobID, Limit: 100000}
	if status != "" && status != "pending" && status != "approved" && status != "stale" {
		query.State = status
	}
	rows, err := e.State.Scan(ctx, query)
	if err != nil {
		return model.Page[model.Proposal]{}, err
	}
	now := time.Now()
	values := []model.Proposal{}
	for _, r := range rows.Items {
		saved, err := store.Decode[proposalRecord](r)
		if err != nil {
			return model.Page[model.Proposal]{}, err
		}
		if !p.Can("proposals:read", saved.View.JobID) {
			continue
		}
		view := effectiveProposal(saved.View, now)
		if status != "" && view.Status != status {
			continue
		}
		values = append(values, e.proposalView(p, view, saved.Overrides))
	}
	return page(values, offset, limit), nil
}
func (e *Engine) PreviewActions(ctx context.Context, p auth.Principal, id string, offset, limit int) (model.Page[model.PreviewAction], error) {
	if err := e.requireList(ctx, p, "proposals:read", ""); err != nil {
		return model.Page[model.PreviewAction]{}, err
	}
	// A preview shares its proposal's ID, so this is two direct reads.
	r, err := e.State.Get(ctx, "proposal", id)
	if err != nil {
		return model.Page[model.PreviewAction]{}, err
	}
	saved, err := store.Decode[proposalRecord](r)
	if err != nil {
		return model.Page[model.PreviewAction]{}, err
	}
	if !p.Can("proposals:read", saved.View.JobID) {
		return model.Page[model.PreviewAction]{}, store.ErrNotFound
	}
	if p.Role != "admin" && saved.Overrides && saved.View.Status != "approved" && saved.View.Status != "applied" {
		return model.Page[model.PreviewAction]{}, auth.ErrForbidden
	}
	plan, err := loadPlan(ctx, e.State, id)
	if err != nil {
		// The plan of an expired or rejected preview is removed; its first page stays on the proposal.
		return model.Page[model.PreviewAction]{}, err
	}
	return page(plan.Actions, offset, limit), nil
}
func (e *Engine) DecideProposal(ctx context.Context, p auth.Principal, id string, approve bool) (model.Proposal, error) {
	if err := e.admin(ctx, p); err != nil {
		return model.Proposal{}, err
	}
	var view model.Proposal
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "proposal", id)
		if err != nil {
			return err
		}
		saved, err := store.Decode[proposalRecord](r)
		if err != nil {
			return err
		}
		if saved.View.Status == "applied" {
			return fail("stale_proposal", "This proposal was already applied.")
		}
		if !approve {
			if saved.View.Status == "rejected" {
				view = saved.View
				return nil
			}
			saved.View.Status = "rejected"
			// A rejected plan can never be applied; do not keep it.
			if err = dropPlan(ctx, tx, id); err != nil {
				return err
			}
			saved.PlanDropped = true
		} else {
			if err = e.proposalCurrent(ctx, tx, saved); err != nil {
				return err
			}
			if saved.View.Status != "pending" && saved.View.Status != "approved" {
				return fail("stale_proposal", "This proposal is no longer awaiting approval.")
			}
			for _, issue := range saved.View.Preview.Issues {
				if issue.Blocking {
					return fail("stale_proposal", "Resolve the blocking preview issues first.")
				}
			}
			if saved.View.Status == "approved" {
				// Repeating an approval changes nothing, including who first gave it.
				view = saved.View
				return nil
			}
			saved.View.Status = "approved"
		}
		decided := time.Now().UTC()
		saved.DecidedBy, saved.DeciderID, saved.DecidedAt = p.Name, p.CredentialID, &decided
		saved.View.DecidedBy, saved.View.DecidedAt = p.Name, &decided
		next, err := store.Encode("proposal", id, saved)
		if err != nil {
			return err
		}
		next.JobID = r.JobID
		next.State = saved.View.Status
		_, err = tx.Put(ctx, next, r.Version)
		view = saved.View
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "proposal", ID: id, JobID: view.JobID})
	}
	return view, err
}
func (e *Engine) proposalCurrent(ctx context.Context, tx *store.Tx, saved proposalRecord) error {
	if !time.Now().Before(saved.View.ExpiresAt) {
		return fail("stale_proposal", "This preview expired; create a new one.")
	}
	r, err := tx.Get(ctx, "job", saved.View.JobID)
	if err != nil {
		return err
	}
	job, err := store.Decode[jobRecord](r)
	if err != nil {
		return err
	}
	if r.State == "deleted" || job.View.Revision != saved.View.ExpectedRevision {
		return fail("stale_proposal", "The job changed after this preview; create a new one.")
	}
	if _, _, _, err = e.rootWithBinding(saved.Job.DestinationRootID, &saved.RootBinding); err != nil {
		return err
	}
	if err = rootCurrent(ctx, tx, e.InstanceID, saved.Job.DestinationRootID, saved.RootBinding); err != nil {
		return err
	}
	return ruleCurrent(ctx, tx, saved.RuleID, saved.RuleHash)
}
