package engine

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// PreviewLimit bounds one preview. A large Drive tree or a long project list takes
// many minutes; the owner can see its progress and cancel it at any time.
const PreviewLimit = time.Hour

// previewActivity is what a running preview is doing right now. It lives in
// memory only: it describes work in this process and ends with it.
type previewActivity struct {
	view    model.PreviewActivity
	cancel  context.CancelFunc
	settled bool // planning is over; it is too late to cancel
}

// startPreviewActivity makes a running preview visible and cancellable. The
// returned context ends when the owner cancels. settle closes it to cancelling once
// planning is over and turns a cancellation into a plain message; end removes it,
// after the result is stored, so a job that is no longer listed has its answer.
func (e *Engine) startPreviewActivity(ctx context.Context, jobID, jobName string, scheduled bool) (_ context.Context, settle func(error) error, end func()) {
	ctx, cancel := context.WithCancel(ctx)
	activity := &previewActivity{cancel: cancel, view: model.PreviewActivity{JobID: jobID, JobName: jobName, Scheduled: scheduled, StartedAt: time.Now().UTC(), Phase: "Starting"}}
	e.activityMu.Lock()
	if e.activity == nil {
		e.activity = map[string]*previewActivity{}
	}
	e.activity[jobID] = activity
	e.activityMu.Unlock()
	e.Events.Publish(events.Change{Kind: "preview", ID: jobID, JobID: jobID})
	settle = func(err error) error {
		e.activityMu.Lock()
		defer e.activityMu.Unlock()
		activity.settled = true
		if activity.view.Cancelling { // even if planning had just finished: a cancelled Run must not download
			return fail("cancelled", "The preview was cancelled. Nothing was downloaded or changed.")
		}
		activity.view.Phase, activity.view.Detail = "Saving the preview", ""
		return err
	}
	end = func() {
		e.activityMu.Lock()
		if e.activity[jobID] == activity {
			delete(e.activity, jobID)
		}
		e.activityMu.Unlock()
		cancel()
		e.Events.Publish(events.Change{Kind: "preview", ID: jobID, JobID: jobID})
	}
	return ctx, settle, end
}

// previewStep updates the activity of a running preview, if there is one.
func (e *Engine) previewStep(jobID string, update func(*model.PreviewActivity)) {
	e.activityMu.Lock()
	defer e.activityMu.Unlock()
	if activity := e.activity[jobID]; activity != nil && !activity.view.Cancelling {
		update(&activity.view)
	}
}

// driveProgress reports a Drive scan as it walks folders.
func (e *Engine) driveProgress(ctx context.Context, jobID string) context.Context {
	e.previewStep(jobID, func(view *model.PreviewActivity) { view.Phase = "Opening the folder" })
	return drive.WithProgress(ctx, func(folders, files int, folder string) {
		if folder == "" {
			folder = "top folder"
		}
		e.previewStep(jobID, func(view *model.PreviewActivity) {
			view.Phase = fmt.Sprintf("Scanned %d %s, %d %s", folders, plural(folders, "folder"), files, plural(files, "file"))
			view.Detail, view.Done = folder, files
		})
	})
}

func plural(count int, word string) string {
	if count == 1 {
		return word
	}
	return word + "s"
}

// webPhase turns a worker phase into words for the owner.
func webPhase(phase string) string {
	switch phase {
	case "starting":
		return "Starting the browser"
	case "checking sign-in":
		return "Checking sign-in"
	case "listing":
		return "Reading the project list"
	case "pausing":
		return "Pausing, to go easy on the site"
	case "waiting-for-space":
		return "Waiting for download space"
	default:
		return "Working"
	}
}

// ActivePreviews lists the previews running now, oldest first.
func (e *Engine) ActivePreviews(ctx context.Context, p auth.Principal) ([]model.PreviewActivity, error) {
	if err := e.requireList(ctx, p, "jobs:read", ""); err != nil {
		return nil, err
	}
	out := []model.PreviewActivity{}
	e.activityMu.Lock()
	for jobID, activity := range e.activity {
		if p.Can("jobs:read", jobID) {
			out = append(out, activity.view)
		}
	}
	e.activityMu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	return out, nil
}

// StopPreviews ends every running preview when the process shuts down. Previews
// asked for over HTTP outlive their request, so nothing else would end them.
func (e *Engine) StopPreviews() {
	e.activityMu.Lock()
	defer e.activityMu.Unlock()
	for _, activity := range e.activity {
		activity.cancel()
	}
}

// CancelPreview stops the preview running for a job. A preview changes nothing,
// so stopping one leaves nothing to clean up.
func (e *Engine) CancelPreview(ctx context.Context, p auth.Principal, jobID string) error {
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	e.activityMu.Lock()
	activity := e.activity[jobID]
	if activity != nil && activity.settled && !activity.view.Cancelling {
		activity = nil
	}
	if activity != nil {
		activity.view.Cancelling = true
		activity.view.Phase = "Cancelling"
	}
	e.activityMu.Unlock()
	if activity == nil {
		return store.ErrNotFound
	}
	activity.cancel()
	e.Events.Publish(events.Change{Kind: "preview", ID: jobID, JobID: jobID})
	return nil
}
