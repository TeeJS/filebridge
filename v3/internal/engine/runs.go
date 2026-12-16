package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

// runRecord is rewritten after every file, so it holds no plan: PlanID names the
// immutable plan record (see plans.go) and the totals it needs are copied in once.
type runRecord struct {
	View                   model.Run
	Principal              auth.Principal
	AuthorizationExpiresAt time.Time
	CancelRequested        bool
	PlanID                 string
	DestinationRootID      string
	PlanErrors, FilesTotal int
	BytesTotal             *int64
	UnknownTotals          bool
	RuleID, RuleHash       string
	RootBinding            transfer.RootBinding
}

// maxConsecutiveFailures stops a run whose files keep failing, for example on a full disk.
const maxConsecutiveFailures = 3

type RunRequest struct {
	ExpectedRevision int64  `json:"expectedRevision"`
	RequestID        string `json:"requestId"`
	// SourceURL and IssueMonth replace the job's own when given, and are saved on the
	// job when the run is queued.
	SourceURL  *string `json:"sourceUrl,omitempty"`
	IssueMonth *string `json:"issueMonth,omitempty"`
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
	if saved.Scheduled && p.Role != "admin" && p.Role != "system" {
		return model.Run{}, auth.ErrForbidden
	}
	if err = e.require(ctx, p, "jobs:run", jobID); err != nil {
		return model.Run{}, err
	}
	if saved.View.Status != "applied" {
		if _, _, _, err = e.rootWithBinding(saved.Job.DestinationRootID, &saved.RootBinding); err != nil {
			return model.Run{}, err
		}
	}
	var result model.Run
	jobChanged := false
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		jobChanged = false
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
		if err = e.proposalCurrent(ctx, tx, saved); err != nil {
			return err
		}
		if saved.Scheduled && current.Role != "admin" && current.Role != "system" {
			return auth.ErrForbidden
		}
		if saved.Scheduled && current.Role == "system" {
			if err = e.scheduleAllowedTx(ctx, tx, jobID, saved.View.ExpectedRevision, true); err != nil {
				return err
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
		if current.Role != "admin" && !job.View.Enabled {
			return auth.ErrForbidden
		}
		// proposalCurrent has just confirmed the job is at the revision this preview was made for.
		unchanged := sameDraft(saved.Job, job.View.JobDraft)
		autonomous := saved.View.Status == "pending" && withinAutonomy(job.View.JobDraft, saved.Job)
		if saved.View.Status != "approved" && !autonomous {
			return auth.ErrForbidden
		}
		if saved.PlanDropped {
			return fail("stale_proposal", "This preview is no longer available; create a new one.")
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
		if _, err = tx.Get(ctx, planKind, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fail("stale_proposal", "This preview is no longer available; create a new one.")
			}
			return err
		}
		// The job's revision moves only when the previewed draft actually changes it.
		if !unchanged {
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
			jobChanged = true
		}
		trigger := "agent"
		if current.Role == "admin" {
			trigger = "manual"
		}
		runPrincipal := current
		if saved.Scheduled && current.Role == "system" {
			trigger, runPrincipal = "schedule", e.Auth.Scheduler(jobID)
		}
		result = model.Run{ID: model.ID(), JobID: jobID, JobName: job.View.Name, Revision: job.View.Revision, State: "queued", Trigger: trigger, ProposalID: id, CreatedAt: time.Now().UTC(), Warnings: []string{}}
		run := runRecord{View: result, Principal: runPrincipal, AuthorizationExpiresAt: saved.View.ExpiresAt, PlanID: id, DestinationRootID: saved.Job.DestinationRootID, PlanErrors: saved.PlanErrors, FilesTotal: saved.PlanFiles, BytesTotal: saved.View.Preview.Counts.Bytes}
		run.RuleID, run.RuleHash, run.UnknownTotals = saved.RuleID, saved.RuleHash, saved.View.Preview.Counts.Files == nil
		run.RootBinding = saved.RootBinding
		if maxQueueAge := time.Now().Add(30 * time.Minute); run.AuthorizationExpiresAt.After(maxQueueAge) {
			run.AuthorizationExpiresAt = maxQueueAge
		}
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
	e.Events.Publish(events.Change{Kind: "proposal", ID: id, JobID: jobID})
	if jobChanged {
		e.Events.Publish(events.Change{Kind: "job", ID: jobID, JobID: jobID})
	}
	e.signal()
	return result, nil
}
func (e *Engine) RunJob(ctx context.Context, p auth.Principal, id string, input RunRequest) (model.Run, error) {
	if err := e.require(ctx, p, "jobs:run", id); err != nil {
		return model.Run{}, err
	}
	if input.SourceURL != nil || input.IssueMonth != nil {
		if err := e.require(ctx, p, "jobs:propose", id); err != nil {
			return model.Run{}, err
		}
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
	proposal, err := e.preview(ctx, p, id, model.PreviewRequest{ExpectedRevision: input.ExpectedRevision, RequestID: input.RequestID, SourceURL: input.SourceURL, IssueMonth: input.IssueMonth}, "jobs:run")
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
	// Clamp before reading, so the rows fetched and the page reported agree.
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	// Failed files come first, so that they are never buried under thousands of good ones.
	rows, err := e.State.Scan(ctx, store.Query{Kind: "outcome", JobID: id, State: "failed", Offset: offset, Limit: limit})
	if err != nil {
		return model.RunDetail{}, err
	}
	rest, err := e.State.Scan(ctx, store.Query{Kind: "outcome", JobID: id, ExcludeStates: []string{"failed"}, Offset: max(0, offset-rows.Total), Limit: limit})
	if err != nil {
		return model.RunDetail{}, err
	}
	rows.Total += rest.Total
	rows.Items = append(rows.Items, rest.Items[:min(len(rest.Items), limit-len(rows.Items))]...)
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
	issues, err := e.planProblems(ctx, saved)
	return model.RunDetail{Run: saved.View, Outcomes: paging, Issues: issues}, err
}

// planProblems returns what the preview of a run had to leave out because of an error.
// These count as failures of the run, but no download was tried, so no outcome names them.
func (e *Engine) planProblems(ctx context.Context, run runRecord) ([]model.Issue, error) {
	out := []model.Issue{}
	if run.PlanErrors == 0 {
		return out, nil
	}
	row, err := e.State.Get(ctx, "proposal", run.View.ProposalID)
	if errors.Is(err, store.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	saved, err := store.Decode[proposalRecord](row)
	if err != nil {
		return out, err
	}
	// A plan lists its errors before the items it merely skipped.
	issues := saved.View.Preview.Issues
	return append(out, issues[:min(len(issues), run.PlanErrors)]...), nil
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
		if current.Role != "admin" && value.Principal.CredentialID != current.CredentialID {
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
	out := model.Inbox{Proposals: []model.Proposal{}, SignIns: []model.Account{}, Failures: []model.Run{}, Recoveries: []model.Recovery{}, Read: []string{}}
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
	if p.Role == "admin" {
		if err := e.ownerInbox(ctx, &out); err != nil {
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
	if e.closed || e.enrolling {
		e.mu.Unlock()
		return errors.New("engine is closed or destination enrollment is in progress")
	}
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
	e.wg.Add(4)
	go func() { defer e.wg.Done(); e.loop(runtimeCtx) }()
	go func() { defer e.wg.Done(); e.scheduleLoop(runtimeCtx) }()
	go func() { defer e.wg.Done(); e.scheduleClaimsLoop(runtimeCtx) }()
	go func() { defer e.wg.Done(); e.notificationLoop(runtimeCtx) }()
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

// loop starts queued runs, oldest first, as many at once as Max runs allows. Jobs of one
// web site take turns, because they share one signed-in browser profile; a run that has
// to wait for that lets others go ahead.
func (e *Engine) loop(ctx context.Context) {
	type ending struct {
		id         string
		retryLater bool
	}
	var started sync.WaitGroup
	defer started.Wait()
	ended := make(chan ending)
	running := map[string]string{} // run ID to the ID of its site rule, if it has one
	resting := map[string]bool{}   // runs to leave alone until the next tick
	timer := time.NewTicker(5 * time.Second)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		if most := e.maxRuns(); len(running) < most {
			rows, err := e.State.Scan(ctx, store.Query{Kind: "run", State: "queued", Limit: 100000})
			if err != nil {
				rows.Items = nil
			}
			for _, row := range slices.Backward(rows.Items) {
				if len(running) >= most {
					break
				}
				if _, already := running[row.ID]; already || resting[row.ID] {
					continue
				}
				// A record that cannot be read is left for execute to report.
				site := ""
				if run, err := store.Decode[runRecord](row); err == nil {
					site = run.RuleID
				}
				if site != "" && slices.Contains(slices.Collect(maps.Values(running)), site) {
					continue
				}
				running[row.ID] = site
				started.Go(func() {
					result := ending{id: row.ID, retryLater: e.execute(ctx, row.ID)}
					select {
					case ended <- result:
					case <-ctx.Done():
					}
				})
			}
		}
		select {
		case <-ctx.Done():
			return
		case run := <-ended:
			delete(running, run.id)
			if run.retryLater {
				// The store could not be read or written. Wait before trying again
				// rather than spinning on the same run.
				resting[run.id] = true
			}
		case <-e.wake:
		case <-timer.C:
			clear(resting)
		}
	}
}

// execute runs one queued run to a final state. It returns true only when the run
// could not be claimed or closed because of a store failure, so the caller backs off.
func (e *Engine) execute(parent context.Context, id string) (retryLater bool) {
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
		total := run.FilesTotal
		run.View.Progress = &model.Progress{Phase: "downloading", BytesTotal: run.BytesTotal}
		if !run.UnknownTotals {
			run.View.Progress.FilesTotal = &total
		}
		next, err := store.Encode("run", id, run)
		if err != nil {
			return err
		}
		next.JobID = r.JobID
		next.State = "running"
		_, err = tx.Put(ctx, next, r.Version)
		return err
	})
	closing := context.WithoutCancel(parent)
	if err != nil {
		if parent.Err() != nil {
			return false
		}
		if run.View.ID == "" {
			// The run row itself could not be read.
			return true
		}
		if run.View.State == "queued" {
			// Refused: revoked credential, changed job or expired authorization.
			return e.finish(closing, id, "failed", safeMessage(err)) != nil
		}
		return false
	}
	e.Events.Publish(events.Change{Kind: "run", ID: id, JobID: run.View.JobID})
	plan, err := loadPlan(ctx, e.State, run.PlanID)
	if err != nil {
		return e.finish(closing, id, "failed", "The approved plan for this run could not be read; create a fresh preview.") != nil
	}
	provider, err := e.jobProvider(ctx, run.View.JobID)
	if err != nil {
		return e.finish(closing, id, "failed", "The job of this run could not be read.") != nil
	}
	source := e.folderSource(provider)
	_, writer, _, err := e.rootWithBinding(run.DestinationRootID, &run.RootBinding)
	if err != nil {
		return e.finish(closing, id, "failed", safeMessage(err)) != nil
	}
	if plan.Web != nil {
		return e.executeWeb(ctx, parent, run, *plan.Web, writer)
	}
	failures := run.PlanErrors
	consecutive := 0
	stoppedEarly := false
	needsLogin := false
	for _, copy := range plan.Copies {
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
			if err = e.dispatchAllowed(ctx, tx, current); err != nil {
				return err
			}
			// Announce the next file before opening its source. Counters still
			// describe only verified, published files recorded by recordOutcome.
			if current.View.Progress != nil {
				current.View.Progress.RelativePath = copy.RelativePath
			}
			next, err := store.Encode("run", id, current)
			if err != nil {
				return err
			}
			next.JobID = latest.JobID
			next.State = latest.State
			_, err = tx.Put(ctx, next, latest.Version)
			return err
		}); err != nil {
			if errors.Is(err, context.Canceled) {
				cancel()
				break
			}
			failures++
			e.recordOutcome(context.WithoutCancel(ctx), id, model.FileOutcome{RelativePath: copy.RelativePath, State: "failed", Message: safeMessage(err)})
			break
		}
		if _, _, _, err = e.rootWithBinding(run.DestinationRootID, &run.RootBinding); err != nil {
			failures++
			e.recordOutcome(context.WithoutCancel(ctx), id, model.FileOutcome{RelativePath: copy.RelativePath, State: "failed", Message: safeMessage(err)})
			break
		}
		e.Events.Publish(events.Change{Kind: "run", ID: id, JobID: run.View.JobID})
		body, openErr := source.Open(ctx, copy.File)
		var result transfer.Result
		if openErr == nil {
			size, _ := copy.File.ByteSize()
			result, openErr = writer.Write(ctx, transfer.Spec{RunID: id, RootID: run.DestinationRootID, RelativePath: copy.RelativePath, ExpectedBytes: size, ExpectedMD5: copy.File.MD5, ExpectedSHA256: copy.File.SHA256, ExpectedQuickXor: copy.File.QuickXor, Destination: copy.Destination, ModifiedAt: copy.File.ModifiedAt(), RootBinding: run.RootBinding, BeforePublish: func(check context.Context) error { return e.checkPublication(check, run) }}, body)
			body.Close()
			e.recoverPublicationRefusal(ctx, run, writer, openErr)
		}
		if openErr != nil {
			if ctx.Err() != nil {
				break
			}
			var refused *drive.Error
			if errors.As(openErr, &refused) && refused.Code == drive.ExportTooLarge {
				// Nothing the owner does here would change that, so it is no reason to
				// mark every run of the job as failed.
				if err = e.recordOutcome(context.WithoutCancel(ctx), id, model.FileOutcome{RelativePath: copy.RelativePath, State: "skipped", Message: refused.Message}); err != nil {
					return e.finish(closing, id, "failed", "Could not record the file result; restart to reconcile the durable journal.") != nil
				}
				continue
			}
			failures++
			if isNeedsLogin(openErr) {
				needsLogin = true
			}
			if err = e.recordOutcome(context.WithoutCancel(ctx), id, model.FileOutcome{RelativePath: copy.RelativePath, State: "failed", Message: safeMessage(openErr)}); err != nil {
				return e.finish(closing, id, "failed", "Could not record the file result; restart to reconcile the durable journal.") != nil
			}
			if needsLogin {
				break
			}
			consecutive++
			if consecutive >= maxConsecutiveFailures {
				stoppedEarly = true
				break
			}
			continue
		}
		consecutive = 0
		if err = e.recordOutcome(context.WithoutCancel(ctx), id, model.FileOutcome{RelativePath: copy.RelativePath, State: "downloaded", Bytes: result.Bytes, SHA256: result.SHA256}); err != nil {
			return e.finish(closing, id, "failed", "Could not record the committed file; restart to reconcile the durable journal.") != nil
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
	if stoppedEarly {
		message = fmt.Sprintf("Stopped after %d files in a row failed; the remaining files were not attempted. Verified successful files were kept.", maxConsecutiveFailures)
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
	return e.finish(closing, id, state, message) != nil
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
	if p.Role != "admin" && !job.View.Enabled {
		return auth.ErrForbidden
	}
	if run.View.Trigger == "schedule" {
		if err = e.scheduleAllowedTx(ctx, tx, run.View.JobID, run.View.Revision, false); err != nil {
			return err
		}
	}
	if run.View.State == "queued" && !time.Now().Before(run.AuthorizationExpiresAt) {
		return fail("stale_proposal", "The queued preview authorization expired.")
	}
	if err = rootCurrent(ctx, tx, e.InstanceID, run.DestinationRootID, run.RootBinding); err != nil {
		return err
	}
	return ruleCurrent(ctx, tx, run.RuleID, run.RuleHash)
}

// recordOutcome stores one file's result and adjusts the run's counters by the
// difference from that file's previous result, so recording the same file twice
// (as startup reconciliation may) never counts it twice and nothing is rescanned.
func (e *Engine) recordOutcome(ctx context.Context, id string, value model.FileOutcome) error {
	jobID := ""
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		outcomeID := model.RequestKey(id, value.RelativePath)
		old, err := tx.Get(ctx, "outcome", outcomeID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		var previous model.FileOutcome
		if err == nil {
			if previous, err = store.Decode[model.FileOutcome](old); err != nil {
				return err
			}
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
		jobID = run.View.JobID
		if previous.State == "downloaded" {
			run.View.Files--
			run.View.Bytes -= previous.Bytes
		}
		if value.State == "downloaded" {
			run.View.Files++
			run.View.Bytes += value.Bytes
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
		e.Events.Publish(events.Change{Kind: "run", ID: id, JobID: jobID})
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
	jobID := ""
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "run", id)
		if err != nil {
			return err
		}
		jobID = r.JobID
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
		if _, err = tx.Put(ctx, next, r.Version); err != nil {
			return err
		}
		return e.notificationForRun(ctx, tx, run.View)
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "run", ID: id, JobID: jobID})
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
				e.mu.Lock()
				e.roots[id].view.Available = false
				e.roots[id].view.Reason = "Recovery files need review before this destination can run."
				e.mu.Unlock()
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
