package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/netguard"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

type proposalRecord struct {
	View               model.Proposal
	Job                model.JobDraft
	Plan               drive.Plan
	ActorID, InputHash string
	RunDate            time.Time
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
	return &drive.Client{HTTP: netguard.NewClient(netguard.Policy{Hosts: []string{"www.googleapis.com", "drive.usercontent.google.com"}, ServiceSuffixes: []string{"googleusercontent.com"}}), Token: e.GoogleAccessToken}
}

func (e *Engine) Preview(ctx context.Context, p auth.Principal, jobID string, input model.PreviewRequest) (model.Proposal, error) {
	return e.preview(ctx, p, jobID, input, "jobs:propose")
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
		return e.proposalView(p, saved.View), nil
	} else if !errors.Is(err, store.ErrNotFound) {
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
	draft := job.View.JobDraft
	if input.SourceURL != nil {
		draft.SourceURL = *input.SourceURL
	}
	if input.IssueMonth != nil {
		draft.IssueMonth = *input.IssueMonth
	}
	if input.RelativeDestination != nil {
		if p.Role != "admin" && *input.RelativeDestination != draft.RelativeDestination {
			return model.Proposal{}, auth.ErrForbidden
		}
		draft.RelativeDestination = *input.RelativeDestination
	}
	if fields := draft.Validate(e.rootViews()); len(fields) > 0 {
		return model.Proposal{}, validation(fields)
	}
	root, _, err := e.Root(draft.DestinationRootID)
	if err != nil {
		return model.Proposal{}, err
	}
	now := time.Now().UTC()
	runDate := now
	if zone, err := time.LoadLocation(draft.Schedule.TimeZone); err == nil {
		runDate = now.In(zone)
	}
	if draft.Provider != "drive" {
		return model.Proposal{}, fail("unavailable", "The browser provider is not available in this build yet.")
	}
	folderID, err := model.DriveFolderID(draft.SourceURL)
	if err != nil {
		return model.Proposal{}, err
	}
	sourceURL, _ := url.Parse(draft.SourceURL)
	planned, err := drive.PlanDrive(ctx, e.driveSource(), root, draft, folderID, sourceURL.Query().Get("resourcekey"), runDate)
	if err != nil {
		return model.Proposal{}, err
	}
	preview := model.Preview{ID: model.ID(), JobID: jobID, Revision: job.View.Revision, CreatedAt: now, Counts: planned.Counts(), Actions: page(planned.Actions, 0, 50), Issues: planned.Issues()}
	view := model.Proposal{ID: model.ID(), JobID: jobID, ExpectedRevision: job.View.Revision, Proposer: p.Name, CreatedAt: now, ExpiresAt: now.Add(30 * time.Minute), Status: "pending", SourceURL: draft.SourceURL, PreviousSourceURL: job.View.SourceURL, IssueMonth: draft.IssueMonth, ResolvedDestination: planned.Destination, RequestID: input.RequestID, Preview: preview}
	saved := proposalRecord{View: view, Job: draft, Plan: planned, ActorID: p.CredentialID, InputHash: hash, RunDate: runDate}
	record, err := store.Encode("proposal", view.ID, saved)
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
		_, err = tx.Put(ctx, record, 0)
		return err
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
		return e.proposalView(p, other.View), nil
	}
	if err != nil {
		return model.Proposal{}, err
	}
	e.Events.Publish(events.Change{Kind: "proposal", ID: view.ID, JobID: jobID})
	return e.proposalView(p, view), nil
}
func (e *Engine) proposalView(p auth.Principal, value model.Proposal) model.Proposal {
	if p.Role != "admin" {
		value.SourceURL = model.RedactURL(value.SourceURL)
		value.PreviousSourceURL = model.RedactURL(value.PreviousSourceURL)
	}
	return value
}
func (e *Engine) ListProposals(ctx context.Context, p auth.Principal, jobID, status string, offset, limit int) (model.Page[model.Proposal], error) {
	if err := e.requireList(ctx, p, "proposals:read", jobID); err != nil {
		return model.Page[model.Proposal]{}, err
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "proposal", JobID: jobID, State: status, Limit: 100000})
	if err != nil {
		return model.Page[model.Proposal]{}, err
	}
	values := []model.Proposal{}
	for _, r := range rows.Items {
		saved, err := store.Decode[proposalRecord](r)
		if err != nil {
			return model.Page[model.Proposal]{}, err
		}
		if !p.Can("proposals:read", saved.View.JobID) {
			continue
		}
		view := saved.View
		if (view.Status == "pending" || view.Status == "approved") && !time.Now().Before(view.ExpiresAt) {
			view.Status = "stale"
			view.StaleReason = "The preview expired; create a new one."
		}
		values = append(values, e.proposalView(p, view))
	}
	return page(values, offset, limit), nil
}
func (e *Engine) PreviewActions(ctx context.Context, p auth.Principal, id string, offset, limit int) (model.Page[model.PreviewAction], error) {
	if err := e.requireList(ctx, p, "proposals:read", ""); err != nil {
		return model.Page[model.PreviewAction]{}, err
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "proposal", Limit: 100000})
	if err != nil {
		return model.Page[model.PreviewAction]{}, err
	}
	for _, r := range rows.Items {
		saved, err := store.Decode[proposalRecord](r)
		if err != nil {
			return model.Page[model.PreviewAction]{}, err
		}
		if saved.View.Preview.ID == id {
			if !p.Can("proposals:read", saved.View.JobID) {
				return model.Page[model.PreviewAction]{}, auth.ErrForbidden
			}
			return page(saved.Plan.Actions, offset, limit), nil
		}
	}
	return model.Page[model.PreviewAction]{}, store.ErrNotFound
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
		} else {
			if err = proposalCurrent(ctx, tx, saved); err != nil {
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
			saved.View.Status = "approved"
		}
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
func proposalCurrent(ctx context.Context, tx *store.Tx, saved proposalRecord) error {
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
	return nil
}
