package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

type runRecord struct {
	View                   model.Run
	Snapshot               proposalRecord
	Principal              auth.Principal
	AuthorizationExpiresAt time.Time
	CancelRequested        bool
}
type RunRequest struct {
	ExpectedRevision int64  `json:"expectedRevision"`
	RequestID        string `json:"requestId"`
}

func (e *Engine) ApplyProposal(ctx context.Context, p auth.Principal, id string) (model.Run, error) {
	r, err := e.State.Get(ctx, "proposal", id)
	if err != nil {
		return model.Run{}, err
	}
	saved, err := store.Decode[proposalRecord](r)
	if err != nil {
		return model.Run{}, err
	}
	jobID := saved.View.JobID
	if err = e.require(ctx, p, "jobs:run", jobID); err != nil {
		return model.Run{}, err
	}
	if _, _, err = e.Root(saved.Job.DestinationRootID); err != nil {
		return model.Run{}, err
	}
	var result model.Run
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		current, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if !current.Can("jobs:run", jobID) {
			return auth.ErrForbidden
		}
		r, err := tx.Get(ctx, "proposal", id)
		if err != nil {
			return err
		}
		saved, err = store.Decode[proposalRecord](r)
		if err != nil {
			return err
		}
		if saved.View.Status == "applied" {
			old, err := tx.Get(ctx, "run", saved.View.RunID)
			if err != nil {
				return err
			}
			run, err := store.Decode[runRecord](old)
			result = run.View
			return err
		}
		if err = proposalCurrent(ctx, tx, saved); err != nil {
			return err
		}
		if saved.View.Status != "approved" && (saved.View.Status != "pending" || saved.Job.Authority != "autonomous") {
			return auth.ErrForbidden
		}
		for _, issue := range saved.View.Preview.Issues {
			if issue.Blocking {
				return fail("stale_proposal", "Resolve the blocking preview issues first.")
			}
		}
		for _, state := range []string{"queued", "running"} {
			active, err := tx.Scan(ctx, store.Query{Kind: "run", JobID: jobID, State: state, Limit: 1})
			if err != nil {
				return err
			}
			if active.Total > 0 {
				return fail("revision_conflict", "This job already has a queued or running transfer.")
			}
		}
		jobRow, err := tx.Get(ctx, "job", jobID)
		if err != nil {
			return err
		}
		job, err := store.Decode[jobRecord](jobRow)
		if err != nil {
			return err
		}
		job.View.JobDraft = saved.Job
		job.View.Revision++
		job.View.UpdatedAt = time.Now().UTC()
		nextJob, err := store.Encode("job", jobID, job)
		if err != nil {
			return err
		}
		nextJob.State = jobRow.State
		if _, err = tx.Put(ctx, nextJob, jobRow.Version); err != nil {
			return err
		}
		trigger := "agent"
		if current.Role == "admin" {
			trigger = "manual"
		}
		result = model.Run{ID: model.ID(), JobID: jobID, JobName: job.View.Name, Revision: job.View.Revision, State: "queued", Trigger: trigger, ProposalID: id, CreatedAt: time.Now().UTC(), Warnings: []string{}}
		run := runRecord{View: result, Snapshot: saved, Principal: current, AuthorizationExpiresAt: saved.View.ExpiresAt}
		nextRun, err := store.Encode("run", result.ID, run)
		if err != nil {
			return err
		}
		nextRun.JobID = jobID
		nextRun.State = "queued"
		nextRun.RequestKey = id
		if _, err = tx.Put(ctx, nextRun, 0); err != nil {
			return err
		}
		saved.View.Status = "applied"
		saved.View.RunID = result.ID
		nextProposal, err := store.Encode("proposal", id, saved)
		if err != nil {
			return err
		}
		nextProposal.JobID = jobID
		nextProposal.State = "applied"
		_, err = tx.Put(ctx, nextProposal, r.Version)
		return err
	})
	if err != nil {
		return model.Run{}, err
	}
	e.Events.Publish(events.Change{Kind: "run", ID: result.ID, JobID: jobID})
	e.Events.Publish(events.Change{Kind: "job", ID: jobID, JobID: jobID})
	e.signal()
	return result, nil
}
func (e *Engine) RunJob(ctx context.Context, p auth.Principal, id string, input RunRequest) (model.Run, error) {
	if err := e.require(ctx, p, "jobs:run", id); err != nil {
		return model.Run{}, err
	}
	if p.Role != "admin" {
		r, err := e.State.Get(ctx, "job", id)
		if err != nil {
			return model.Run{}, err
		}
		job, err := store.Decode[jobRecord](r)
		if err != nil {
			return model.Run{}, err
		}
		if job.View.Authority != "autonomous" {
			return model.Run{}, auth.ErrForbidden
		}
	}
	proposal, err := e.preview(ctx, p, id, model.PreviewRequest{ExpectedRevision: input.ExpectedRevision, RequestID: input.RequestID}, "jobs:run")
	if err != nil {
		return model.Run{}, err
	}
	if p.Role == "admin" && proposal.Status != "applied" {
		if _, err = e.DecideProposal(ctx, p, proposal.ID, true); err != nil {
			return model.Run{}, err
		}
	}
	return e.ApplyProposal(ctx, p, proposal.ID)
}
func (e *Engine) ListRuns(ctx context.Context, p auth.Principal, jobID, states string, offset, limit int) (model.Page[model.Run], error) {
	if err := e.requireList(ctx, p, "runs:read", jobID); err != nil {
		return model.Page[model.Run]{}, err
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "run", JobID: jobID, Limit: 100000})
	if err != nil {
		return model.Page[model.Run]{}, err
	}
	out := []model.Run{}
	wanted := map[string]bool{}
	for _, state := range strings.Split(states, ",") {
		if state != "" {
			wanted[state] = true
		}
	}
	for _, r := range rows.Items {
		value, err := store.Decode[runRecord](r)
		if err != nil {
			return model.Page[model.Run]{}, err
		}
		if !p.Can("runs:read", value.View.JobID) || (len(wanted) > 0 && !wanted[value.View.State]) {
			continue
		}
		out = append(out, value.View)
	}
	return page(out, offset, limit), nil
}
func (e *Engine) GetRun(ctx context.Context, p auth.Principal, id string, offset, limit int) (model.RunDetail, error) {
	r, err := e.State.Get(ctx, "run", id)
	if err != nil {
		return model.RunDetail{}, err
	}
	saved, err := store.Decode[runRecord](r)
	if err != nil {
		return model.RunDetail{}, err
	}
	if err = e.require(ctx, p, "runs:read", saved.View.JobID); err != nil {
		return model.RunDetail{}, err
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "outcome", JobID: id, Offset: offset, Limit: limit})
	if err != nil {
		return model.RunDetail{}, err
	}
	out := []model.FileOutcome{}
	for _, r := range rows.Items {
		value, err := store.Decode[model.FileOutcome](r)
		if err != nil {
			return model.RunDetail{}, err
		}
		out = append(out, value)
	}
	paging := page([]model.FileOutcome{}, offset, limit)
	paging.Items = out
	paging.Total = rows.Total
	paging.Offset = offset
	return model.RunDetail{Run: saved.View, Outcomes: paging}, nil
}
func (e *Engine) CancelRun(ctx context.Context, p auth.Principal, id string) (model.Run, error) {
	var view model.Run
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "run", id)
		if err != nil {
			return err
		}
		value, err := store.Decode[runRecord](r)
		if err != nil {
			return err
		}
		current, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if !current.Can("jobs:run", value.View.JobID) {
			return auth.ErrForbidden
		}
		if value.View.State != "queued" && value.View.State != "running" {
			view = value.View
			return nil
		}
		value.CancelRequested = true
		if value.View.State == "queued" {
			now := time.Now().UTC()
			value.View.State = "cancelled"
			value.View.FinishedAt = &now
		}
		next, err := store.Encode("run", id, value)
		if err != nil {
			return err
		}
		next.JobID = r.JobID
		next.State = value.View.State
		_, err = tx.Put(ctx, next, r.Version)
		view = value.View
		return err
	})
	if err == nil {
		e.mu.Lock()
		if cancel := e.cancels[id]; cancel != nil {
			cancel()
		}
		e.mu.Unlock()
		e.Events.Publish(events.Change{Kind: "run", ID: id, JobID: view.JobID})
	}
	return view, err
}
func (e *Engine) Inbox(ctx context.Context, p auth.Principal) (model.Inbox, error) {
	out := model.Inbox{Proposals: []model.Proposal{}, SignIns: []model.Account{}, Failures: []model.Run{}, Recoveries: []model.Recovery{}}
	if p.HasScope("proposals:read") {
		proposals, err := e.ListProposals(ctx, p, "", "pending", 0, 200)
		if err != nil {
			return out, err
		}
		out.Proposals = proposals.Items
	}
	if p.HasScope("accounts:read") {
		accounts, err := e.Accounts(ctx, p)
		if err != nil {
			return out, err
		}
		for _, account := range accounts {
			if account.State == "needs_login" {
				out.SignIns = append(out.SignIns, account)
			}
		}
	}
	if p.HasScope("runs:read") {
		runs, err := e.ListRuns(ctx, p, "", "failed,interrupted,needs_login", 0, 200)
		if err != nil {
			return out, err
		}
		out.Failures = runs.Items
		out.Recoveries, err = e.Recoveries(ctx, p)
		if err != nil {
			return out, err
		}
	}
	if _, err := e.Auth.Revalidate(ctx, p); err != nil {
		return out, err
	}
	return out, nil
}
func (e *Engine) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Start is the only operation that arms execution. Startup recovery never reruns
// an interrupted transfer; it reconciles already committed bytes and stops it.
func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	if e.stop != nil {
		e.mu.Unlock()
		return errors.New("engine runtime already started")
	}
	runtimeCtx, cancel := context.WithCancel(ctx)
	e.stop = cancel
	e.mu.Unlock()
	if err := e.recoverRuns(runtimeCtx); err != nil {
		cancel()
		e.mu.Lock()
		e.stop = nil
		e.mu.Unlock()
		return err
	}
	e.wg.Add(1)
	go func() { defer e.wg.Done(); e.loop(runtimeCtx) }()
	return nil
}
func (e *Engine) Stop() {
	e.mu.Lock()
	cancel := e.stop
	e.mu.Unlock()
	if cancel != nil {
		cancel()
		e.wg.Wait()
		e.mu.Lock()
		e.stop = nil
		e.mu.Unlock()
	}
}
func (e *Engine) loop(ctx context.Context) {
	timer := time.NewTicker(5 * time.Second)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		rows, err := e.State.Scan(ctx, store.Query{Kind: "run", State: "queued", Limit: 100000})
		if err == nil && len(rows.Items) > 0 {
			e.execute(ctx, rows.Items[len(rows.Items)-1].ID)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		case <-timer.C:
		}
	}
}
func (e *Engine) execute(parent context.Context, id string) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	e.mu.Lock()
	e.cancels[id] = cancel
	e.mu.Unlock()
	defer func() { e.mu.Lock(); delete(e.cancels, id); e.mu.Unlock() }()
	var run runRecord
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "run", id)
		if err != nil {
			return err
		}
		run, err = store.Decode[runRecord](r)
		if err != nil {
			return err
		}
		if run.View.State != "queued" {
			return errors.New("run is no longer queued")
		}
		if err = e.dispatchAllowed(ctx, tx, run); err != nil {
			return err
		}
		now := time.Now().UTC()
		run.View.State = "running"
		run.View.StartedAt = &now
		total := len(run.Snapshot.Plan.Copies)
		run.View.Progress = &model.Progress{Phase: "downloading", FilesTotal: &total, BytesTotal: run.Snapshot.View.Preview.Counts.Bytes}
		next, err := store.Encode("run", id, run)
		if err != nil {
			return err
		}
		next.JobID = r.JobID
		next.State = "running"
		_, err = tx.Put(ctx, next, r.Version)
		return err
	})
	if err != nil {
		if run.View.ID != "" && run.View.State == "queued" {
			e.finish(context.WithoutCancel(parent), id, "failed", safeMessage(err))
		}
		return
	}
	e.Events.Publish(events.Change{Kind: "run", ID: id, JobID: run.View.JobID})
	source := e.driveSource()
	_, writer, err := e.Root(run.Snapshot.Job.DestinationRootID)
	if err != nil {
		e.finish(context.WithoutCancel(parent), id, "failed", safeMessage(err))
		return
	}
	failures := len(run.Snapshot.Plan.Errors)
	needsLogin := false
	for _, copy := range run.Snapshot.Plan.Copies {
		if ctx.Err() != nil {
			break
		}
		if err = e.State.Update(ctx, func(tx *store.Tx) error {
			latest, err := tx.Get(ctx, "run", id)
			if err != nil {
				return err
			}
			current, err := store.Decode[runRecord](latest)
			if err != nil {
				return err
			}
			if current.CancelRequested {
				return context.Canceled
			}
			return e.dispatchAllowed(ctx, tx, current)
		}); err != nil {
			if errors.Is(err, context.Canceled) {
				cancel()
				break
			}
			failures++
			e.recordOutcome(context.WithoutCancel(ctx), id, model.FileOutcome{RelativePath: copy.RelativePath, State: "failed", Message: safeMessage(err)})
			break
		}
		if _, _, err = e.Root(run.Snapshot.Job.DestinationRootID); err != nil {
			failures++
			e.recordOutcome(context.WithoutCancel(ctx), id, model.FileOutcome{RelativePath: copy.RelativePath, State: "failed", Message: safeMessage(err)})
			break
		}
		body, openErr := source.Open(ctx, copy.File)
		var result transfer.Result
		if openErr == nil {
			size, _ := copy.File.ByteSize()
			result, openErr = writer.Write(ctx, transfer.Spec{RunID: id, RootID: run.Snapshot.Job.DestinationRootID, RelativePath: copy.RelativePath, ExpectedBytes: size, ExpectedMD5: copy.File.MD5, ExpectedSHA256: copy.File.SHA256, Destination: copy.Destination, ModifiedAt: copy.File.ModifiedAt()}, body)
			body.Close()
		}
		if openErr != nil {
			if ctx.Err() != nil {
				break
			}
			failures++
			if isNeedsLogin(openErr) {
				needsLogin = true
			}
			if err = e.recordOutcome(context.WithoutCancel(ctx), id, model.FileOutcome{RelativePath: copy.RelativePath, State: "failed", Message: safeMessage(openErr)}); err != nil {
				e.finish(context.WithoutCancel(parent), id, "failed", "Could not record the file result; restart to reconcile the durable journal.")
				return
			}
			if needsLogin {
				break
			}
			continue
		}
		if err = e.recordOutcome(context.WithoutCancel(ctx), id, model.FileOutcome{RelativePath: copy.RelativePath, State: "downloaded", Bytes: result.Bytes, SHA256: result.SHA256}); err != nil {
			e.finish(context.WithoutCancel(parent), id, "failed", "Could not record the committed file; restart to reconcile the durable journal.")
			return
		}
		if len(result.Warnings) > 0 {
			e.addWarnings(context.WithoutCancel(ctx), id, result.Warnings)
		}
	}
	state, message := "succeeded", ""
	if failures > 0 {
		state = "failed"
		message = fmt.Sprintf("%d item errors/conflicts; verified successful files were kept.", failures)
	}
	if needsLogin {
		state = "needs_login"
		message = "Reconnect the source account in Accounts."
	}
	if ctx.Err() != nil {
		state = "cancelled"
		if parent.Err() != nil {
			state = "interrupted"
			message = "Engine stopped; completed verified files were kept."
		}
	}
	e.finish(context.WithoutCancel(parent), id, state, message)
}
func (e *Engine) dispatchAllowed(ctx context.Context, tx *store.Tx, run runRecord) error {
	if run.CancelRequested {
		return context.Canceled
	}
	p, err := e.Auth.RevalidateTx(ctx, tx, run.Principal)
	if err != nil {
		return err
	}
	if !p.Can("jobs:run", run.View.JobID) {
		return auth.ErrForbidden
	}
	jobRow, err := tx.Get(ctx, "job", run.View.JobID)
	if err != nil {
		return err
	}
	job, err := store.Decode[jobRecord](jobRow)
	if err != nil {
		return err
	}
	if jobRow.State == "deleted" || job.View.Revision != run.View.Revision {
		return fail("revision_conflict", "The job changed after this run was queued.")
	}
	if run.View.State == "queued" && !time.Now().Before(run.AuthorizationExpiresAt) {
		return fail("stale_proposal", "The queued preview authorization expired.")
	}
	return nil
}
func (e *Engine) recordOutcome(ctx context.Context, id string, value model.FileOutcome) error {
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		outcomeID := model.RequestKey(id, value.RelativePath)
		old, err := tx.Get(ctx, "outcome", outcomeID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		next, err := store.Encode("outcome", outcomeID, value)
		if err != nil {
			return err
		}
		next.JobID = id
		next.State = value.State
		if _, err = tx.Put(ctx, next, old.Version); err != nil {
			return err
		}
		r, err := tx.Get(ctx, "run", id)
		if err != nil {
			return err
		}
		run, err := store.Decode[runRecord](r)
		if err != nil {
			return err
		}
		rows, err := tx.Scan(ctx, store.Query{Kind: "outcome", JobID: id, State: "downloaded", Limit: 100000})
		if err != nil {
			return err
		}
		run.View.Files = 0
		run.View.Bytes = 0
		for _, row := range rows.Items {
			outcome, err := store.Decode[model.FileOutcome](row)
			if err != nil {
				return err
			}
			run.View.Files++
			run.View.Bytes += outcome.Bytes
		}
		if run.View.Progress != nil {
			run.View.Progress.FilesDone = run.View.Files
			run.View.Progress.BytesDone = run.View.Bytes
			run.View.Progress.RelativePath = value.RelativePath
		}
		updated, err := store.Encode("run", id, run)
		if err != nil {
			return err
		}
		updated.JobID = r.JobID
		updated.State = run.View.State
		_, err = tx.Put(ctx, updated, r.Version)
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "run", ID: id})
	}
	return err
}
func (e *Engine) addWarnings(ctx context.Context, id string, warnings []string) error {
	return e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "run", id)
		if err != nil {
			return err
		}
		run, err := store.Decode[runRecord](r)
		if err != nil {
			return err
		}
		run.View.Warnings = append(run.View.Warnings, warnings...)
		next, err := store.Encode("run", id, run)
		if err != nil {
			return err
		}
		next.JobID = r.JobID
		next.State = r.State
		_, err = tx.Put(ctx, next, r.Version)
		return err
	})
}
func (e *Engine) finish(ctx context.Context, id, state, message string) error {
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "run", id)
		if err != nil {
			return err
		}
		run, err := store.Decode[runRecord](r)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		run.View.State = state
		run.View.Error = message
		run.View.FinishedAt = &now
		run.View.Progress = nil
		next, err := store.Encode("run", id, run)
		if err != nil {
			return err
		}
		next.JobID = r.JobID
		next.State = state
		_, err = tx.Put(ctx, next, r.Version)
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "run", ID: id})
	}
	return err
}
func (e *Engine) recoverRuns(ctx context.Context) error {
	for id := range e.roots {
		_, writer, err := e.Root(id)
		if err != nil {
			continue
		}
		for _, err := range writer.Recover(ctx, id) {
			if err != nil {
				e.roots[id].view.Available = false
				e.roots[id].view.Reason = "Recovery files need review before this destination can run."
				e.Events.Publish(events.Change{Kind: "recovery"})
			}
		}
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "run", State: "running", Limit: 100000})
	if err != nil {
		return err
	}
	for _, r := range rows.Items {
		intents, err := e.State.Scan(ctx, store.Query{Kind: "intent", JobID: r.ID, Limit: 100000})
		if err != nil {
			return err
		}
		for _, row := range intents.Items {
			intent, err := store.Decode[transfer.Intent](row)
			if err != nil {
				return err
			}
			if intent.Outcome == "committed" && intent.State == "cleaned" {
				if err = e.recordOutcome(ctx, r.ID, model.FileOutcome{RelativePath: intent.RelativePath, State: "downloaded", Bytes: intent.Bytes, SHA256: intent.SHA256}); err != nil {
					return err
				}
			}
		}
		if err = e.finish(ctx, r.ID, "interrupted", "The previous engine stopped. Verified committed files were reconciled; create a fresh run for the remainder."); err != nil {
			return err
		}
	}
	return nil
}
func isNeedsLogin(err error) bool {
	var service *Error
	if errors.As(err, &service) {
		return service.Code == "needs_login"
	}
	var google *drive.Error
	if errors.As(err, &google) {
		return google.Code == "needs_login"
	}
	return false
}

var urlText = regexp.MustCompile(`(?i)https?://[^\s<>]+`)

func safeMessage(err error) string {
	if err == nil {
		return ""
	}
	message := urlText.ReplaceAllString(err.Error(), "<redacted URL>")
	if len(message) > 1000 {
		message = message[:1000]
	}
	return message
}
