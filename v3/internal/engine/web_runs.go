package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/pathguard"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

// webActivity says in words what the browser worker is doing.
func webActivity(event browserworker.Event) string {
	if event.Type == browserworker.EventProgress {
		file := fmt.Sprintf("file %d of %d", event.File, event.FileCount)
		if event.Filename == "" {
			return "Waiting for the site to start " + file
		}
		if event.Bytes < 1<<20 {
			return fmt.Sprintf("Downloading %s · %d KB", file, event.Bytes>>10)
		}
		return fmt.Sprintf("Downloading %s · %.1f MB", file, float64(event.Bytes)/(1<<20))
	}
	switch event.Phase {
	case "pausing":
		return fmt.Sprintf("Pausing %d seconds", event.Seconds)
	case "downloading":
		return "Opening the downloads"
	}
	return webPhase(event.Phase)
}

// runActivity shows what a running job is doing right now.
func (e *Engine) runActivity(ctx context.Context, id, phase, relativePath string) error {
	jobID := ""
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := tx.Get(ctx, "run", id)
		if err != nil {
			return err
		}
		run, err := store.Decode[runRecord](row)
		if err != nil || run.View.Progress == nil {
			return err
		}
		jobID = run.View.JobID
		run.View.Progress.Phase, run.View.Progress.RelativePath = phase, relativePath
		next, err := store.Encode("run", id, run)
		if err != nil {
			return err
		}
		next.JobID, next.State = row.JobID, row.State
		_, err = tx.Put(ctx, next, row.Version)
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "run", ID: id, JobID: jobID})
	}
	return err
}

// workerReason is what the browser worker says went wrong with an item. The text is
// cleaned on arrival; addresses are taken out here.
func workerReason(event browserworker.Event, otherwise string) string {
	if event.Error == "" {
		return otherwise
	}
	return safeMessage(errors.New(event.Error))
}

// taskStopped says why a task of the browser worker ended early: the engine's own
// reason for leaving it, or else the worker's.
func taskStopped(end browserworker.Event, streamErr error) string {
	reason := workerReason(end, "The browser worker gave no reason.")
	if streamErr != nil {
		reason = safeMessage(workerFailure(streamErr))
	}
	if !strings.HasSuffix(reason, ".") {
		reason += "."
	}
	return reason
}

func (e *Engine) executeWeb(ctx, parent context.Context, run runRecord, plan webPlan, writer *transfer.Writer) bool {
	closing := context.WithoutCancel(parent)
	if len(plan.Items) == 0 {
		state, message := "succeeded", ""
		if run.PlanErrors > 0 {
			state, message = "failed", "Source item conflicts were excluded; no files were written."
		}
		return e.finish(closing, run.View.ID, state, message) != nil
	}
	if e.Options.Worker == nil {
		return e.finish(closing, run.View.ID, "failed", "The browser worker is not configured.") != nil
	}
	ids := []string{}
	authorized := map[string]webItem{}
	for _, item := range plan.Items {
		ids = append(ids, item.ID)
		authorized[item.ID] = item
	}
	task := e.webTask(plan, browserworker.KindCrawl, ids, []string{})
	task.MaxItems = len(ids)
	if plan.Draft.Web.MaxCollections != nil {
		// Open only the drops that hold the previewed items, not the whole list again.
		for _, item := range plan.Items {
			if item.CollectionID == "" {
				task.CollectionIDs = nil
				break
			}
			if !slices.Contains(task.CollectionIDs, item.CollectionID) {
				task.CollectionIDs = append(task.CollectionIDs, item.CollectionID)
			}
		}
	}
	if task.Limits.MaxFileBytes > e.Options.WebMaxFileBytes {
		task.Limits.MaxFileBytes = e.Options.WebMaxFileBytes
	}
	defer e.cleanupWebTask(task.TaskID)
	var active webItem
	staged := []browserworker.Event{}
	failures := run.PlanErrors
	completed := map[string]bool{}
	releaseWarned := false
	end, streamErr := e.Options.Worker.RunTask(ctx, task, func(event browserworker.Event) error {
		switch event.Type {
		case browserworker.EventPhase, browserworker.EventProgress:
			place := ""
			if len(plan.Items) > 1 {
				place = fmt.Sprintf("Item %d of %d · ", min(len(completed)+1, len(plan.Items)), len(plan.Items))
			}
			at := ""
			if active.ID != "" && !completed[active.ID] {
				at = path.Join(plan.Destination, active.Folder, event.Filename)
			}
			// Only a display: a write that fails must not end the download.
			_ = e.runActivity(ctx, run.View.ID, place+webActivity(event), at)
		case browserworker.EventItemStart:
			item, ok := authorized[event.ItemID]
			if !ok {
				return fail("stale_proposal", "The worker returned an item outside this preview.")
			}
			folder, err := resolvedWebFolder(plan, event)
			if err != nil {
				return err
			}
			if folder != item.Folder || event.Name != item.Name || event.Collection != item.Collection || event.IssueDate != item.IssueDate {
				return fail("stale_proposal", "A source item changed after preview; create a fresh preview.")
			}
			active = item
			staged = []browserworker.Event{}
		case browserworker.EventFileStaged:
			staged = append(staged, event)
		case browserworker.EventItemDone:
			item, ok := authorized[event.ItemID]
			if !ok {
				return fail("stale_proposal", "The worker returned an item outside this preview.")
			}
			completed[item.ID] = true
			if !event.OK && event.ErrorKind == "site-no-file" {
				// The site says it has nothing to give: not a failure of the run, and the next run looks again.
				return e.recordOutcome(closing, run.View.ID, model.FileOutcome{RelativePath: path.Join(plan.Destination, item.Folder), State: "skipped", Message: workerReason(event, "The site says this item has no file.") + " Nothing of it was saved; the next run looks again."})
			}
			if !event.OK {
				failures++
				return e.recordOutcome(closing, run.View.ID, model.FileOutcome{RelativePath: path.Join(plan.Destination, item.Folder), State: "failed", Message: workerReason(event, "This item could not be downloaded completely.") + " Nothing of it was saved; the next run tries again."})
			}
			if active.ID != item.ID {
				return fail("unavailable", "The worker completed an item without its authorized start.")
			}
			if err := e.publishWebItem(ctx, run, plan, item, task.TaskID, staged, writer); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				failures++
				if saveErr := e.recordOutcome(closing, run.View.ID, model.FileOutcome{RelativePath: path.Join(plan.Destination, item.Folder), State: "failed", Message: safeMessage(err)}); saveErr != nil {
					return saveErr
				}
				// Changed authority, a failed journal or unsafe path stops this stream.
				return err
			}
			if err := e.Options.Worker.ReleaseItem(ctx, task.TaskID, item.ID); err != nil && !releaseWarned {
				releaseWarned = true
				if err = e.addWarnings(closing, run.View.ID, []string{"Finished items were saved, but their temporary download spool could not be released yet; it may remain until task cleanup or worker retention."}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	state, message := "succeeded", ""
	if failures > 0 || len(completed) != len(plan.Items) {
		state, message = "failed", fmt.Sprintf("%d item errors/conflicts or missing completions; verified successful files were kept.", failures+len(plan.Items)-len(completed))
	}
	if streamErr != nil || !end.OK {
		state, message = "failed", "The browser task did not finish: "+taskStopped(end, streamErr)+" Finished items were kept; the next run tries the rest again."
	}
	if end.ErrorKind == browserworker.EndNeedsLogin {
		state, message = "needs_login", "Sign in again from Accounts; incomplete items remain unseen."
		if err := e.webAccount(closing, plan.Rule.ID, plan.Rule.Name, "needs_login"); err != nil {
			message = "Could not save account status; sign in again from Accounts."
		}
	}
	if end.ErrorKind == browserworker.EndSpoolFull || browserworker.KindOf(streamErr) == browserworker.KindSpoolFull {
		state, message = "failed", "The download spool is full; finished items were kept and the rest remain unseen."
	}
	if ctx.Err() != nil {
		state = "cancelled"
		if parent.Err() != nil {
			state, message = "interrupted", "Engine stopped; completed verified items were kept."
		}
	}
	return e.finish(closing, run.View.ID, state, message) != nil
}

func (e *Engine) publishWebItem(ctx context.Context, run runRecord, plan webPlan, item webItem, taskID string, staged []browserworker.Event, writer *transfer.Writer) error {
	root, _, _, err := e.rootWithBinding(run.DestinationRootID, &run.RootBinding)
	if err != nil {
		return err
	}
	// Validate every staged file and every target before the first destination
	// write for this item. No filename was known at preview, so differing existing
	// files are conflicts; this path never authorizes an overwrite.
	targets := make([]string, len(staged))
	same := make([]bool, len(staged))
	selected := make([]bool, len(staged))
	for i, file := range staged {
		if _, err = e.Options.Worker.VerifyArtifact(ctx, taskID, file); err != nil {
			return workerFailure(err)
		}
		targets[i] = path.Join(plan.Destination, item.Folder, file.Filename)
		if pathguard.Relative(targets[i]) != nil {
			return fail("unavailable", "A source file has an unsafe destination path.")
		}
		selected[i] = drive.FileSelected(plan.Draft.Include, plan.Draft.Exclude, file.Filename, path.Join(item.Folder, file.Filename))
		if !selected[i] {
			continue
		}
		if err = drive.CheckExistingName(root, targets[i]); err != nil {
			return fail("unavailable", "A destination name differs only by case or Unicode normalization; resolve it before retrying.")
		}
		info, err := transfer.InspectInfo(root, targets[i])
		if err != nil {
			return fail("unavailable", "A destination or recovery file needs review; existing bytes were kept.")
		}
		if info != nil {
			before, err := transfer.InspectContext(ctx, root, targets[i])
			if err != nil {
				return err
			}
			if !before.Exists || before.SHA256 != file.SHA256 || info.Size() != file.Bytes {
				return fail("unavailable", "A differing destination file already exists; it was preserved and this item remains unseen.")
			}
			same[i] = true
		}
	}
	outcomes := []model.FileOutcome{}
	anySelected := false
	for _, yes := range selected {
		anySelected = anySelected || yes
	}
	if !anySelected {
		if err = e.recordOutcome(ctx, run.View.ID, model.FileOutcome{RelativePath: path.Join(plan.Destination, item.Folder), State: "skipped", Message: "All files of this item were excluded by the configured filters."}); err != nil {
			return err
		}
	}
	for i, file := range staged {
		if !selected[i] {
			continue
		}
		if err = e.checkWebDispatch(ctx, run); err != nil {
			return err
		}
		if _, _, _, err = e.rootWithBinding(run.DestinationRootID, &run.RootBinding); err != nil {
			return err
		}
		if err = drive.CheckExistingName(root, targets[i]); err != nil {
			return fail("unavailable", "A portable destination name conflict appeared; existing files were preserved.")
		}
		message := ""
		if same[i] {
			message = "Verified an existing identical file; no replacement was needed."
		} else {
			result, err := e.writeWebArtifact(ctx, writer, run, targets[i], taskID, file)
			if err != nil {
				return err
			}
			if len(result.Warnings) > 0 {
				if err = e.addWarnings(ctx, run.View.ID, result.Warnings); err != nil {
					return err
				}
			}
		}
		outcome := model.FileOutcome{RelativePath: targets[i], State: "downloaded", Bytes: file.Bytes, SHA256: file.SHA256, Message: message}
		if err = e.recordOutcome(ctx, run.View.ID, outcome); err != nil {
			return err
		}
		outcomes = append(outcomes, outcome)
	}
	period := item.IssueDate
	if period == "" {
		period = plan.IssueDate
	}
	if period == "" {
		period = plan.RunDate
	}
	period = period[:7]
	return e.State.Update(ctx, func(tx *store.Tx) error {
		latest, err := tx.Get(ctx, "run", run.View.ID)
		if err != nil {
			return err
		}
		current, err := store.Decode[runRecord](latest)
		if err != nil {
			return err
		}
		if err = e.dispatchAllowed(ctx, tx, current); err != nil {
			return err
		}
		id := model.RequestKey(plan.Scope, item.ID)
		old, err := tx.Get(ctx, "web_seen", id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		next, err := store.Encode("web_seen", id, webSeen{ItemID: item.ID, IssuePeriod: period, RuleHash: plan.RuleHash, RunID: run.View.ID, CollectionID: item.CollectionID, Files: outcomes, CompletedAt: time.Now().UTC()})
		if err != nil {
			return err
		}
		next.JobID, next.State = plan.Scope, "complete"
		_, err = tx.Put(ctx, next, old.Version)
		return err
	})
}
func (e *Engine) checkWebDispatch(ctx context.Context, run runRecord) error {
	return e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := tx.Get(ctx, "run", run.View.ID)
		if err != nil {
			return err
		}
		current, err := store.Decode[runRecord](row)
		if err != nil {
			return err
		}
		return e.dispatchAllowed(ctx, tx, current)
	})
}
func (e *Engine) writeWebArtifact(ctx context.Context, writer *transfer.Writer, run runRecord, target, taskID string, file browserworker.Event) (transfer.Result, error) {
	copyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader, pipe := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := e.Options.Worker.CopyArtifact(copyCtx, taskID, file, pipe)
		pipe.CloseWithError(err)
		done <- err
	}()
	result, err := writer.Write(copyCtx, transfer.Spec{RunID: run.View.ID, RootID: run.DestinationRootID, RelativePath: target, ExpectedBytes: &file.Bytes, ExpectedSHA256: file.SHA256, Destination: transfer.Destination{}, RootBinding: run.RootBinding, BeforePublish: func(check context.Context) error { return e.checkPublication(check, run) }}, reader)
	reader.CloseWithError(err)
	cancel()
	copyErr := <-done
	e.recoverPublicationRefusal(ctx, run, writer, err)
	if err == nil {
		err = copyErr
	}
	return result, err
}
