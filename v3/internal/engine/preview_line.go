package engine

import (
	"context"
	"slices"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// previewPlaces is how many previews of the owner and agents run at once. The owner's
// further ones wait in line; a scheduled preview has a place of its own.
const previewPlaces = 2

// previewTicket is one of the owner's previews waiting in line. e.mu guards called.
type previewTicket struct {
	jobID  string
	turn   chan struct{}
	called bool
}

// heldPlace is a preview's permission to run.
type heldPlace struct {
	ctx     context.Context
	leave   func()
	explain func(error) error
}

// previewPlace gives a preview its place. When all are taken, the owner's preview waits
// for its turn, visible and cancellable like a running one. Agents are told to retry.
func (e *Engine) previewPlace(ctx context.Context, jobID string, p auth.Principal) (heldPlace, error) {
	e.mu.Lock()
	if slices.ContainsFunc(e.previewLine, func(ticket *previewTicket) bool { return ticket.jobID == jobID }) {
		e.mu.Unlock()
		return heldPlace{}, previewBusy("A preview for this job is already waiting for its turn.")
	}
	_, running := e.previewing[jobID]
	release, err := e.claimPreview(jobID, p)
	if err == nil || running || p.Role != "admin" {
		e.mu.Unlock()
		return heldPlace{ctx: ctx, leave: release, explain: func(err error) error { return err }}, err
	}
	ticket := &previewTicket{jobID: jobID, turn: make(chan struct{})}
	e.previewLine = append(e.previewLine, ticket)
	// A scheduled preview may hold the last place in claimPreview's count, or one may have
	// ended just now; either way this calls whoever can go.
	e.callPreviews()
	e.mu.Unlock()

	name := ""
	if row, err := e.State.Get(ctx, "job", jobID); err == nil {
		if job, err := store.Decode[jobRecord](row); err == nil {
			name = job.View.Name
		}
	}
	waiting, explain, end := e.startPreviewActivity(ctx, jobID, name, false)
	e.previewStep(jobID, func(view *model.PreviewActivity) { view.Phase, view.Waiting = "Waiting for its turn", true })
	e.Events.Publish(events.Change{Kind: "preview", ID: jobID, JobID: jobID})
	select {
	case <-ticket.turn:
		// The waiting entry stays until the preview's own replaces it, so that the job is
		// never missing from the list in between.
		return heldPlace{ctx: waiting, leave: func() { e.releasePreview(jobID); end() }, explain: explain}, nil
	case <-waiting.Done():
		e.mu.Lock()
		called := ticket.called
		e.previewLine = slices.DeleteFunc(e.previewLine, func(other *previewTicket) bool { return other == ticket })
		e.mu.Unlock()
		if called {
			e.releasePreview(jobID)
		}
		err := explain(waiting.Err())
		end()
		return heldPlace{}, err
	}
}

func (e *Engine) releasePreview(jobID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.previewing, jobID)
	e.callPreviews()
}

// callPreviews hands free places to those first in line. The caller holds e.mu.
func (e *Engine) callPreviews() {
	for len(e.previewLine) > 0 {
		taken := 0
		for _, role := range e.previewing {
			if role != "system" {
				taken++
			}
		}
		if taken >= previewPlaces {
			return
		}
		next := e.previewLine[0]
		e.previewLine = e.previewLine[1:]
		e.previewing[next.jobID], next.called = "admin", true
		close(next.turn)
	}
}
