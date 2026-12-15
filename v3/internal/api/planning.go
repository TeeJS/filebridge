package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/engine"
)

// lostOutcomeLife is how long the answer to a dropped request is kept for a repeat.
const lostOutcomeLife = 15 * time.Minute

// lostOutcomes holds failures whose request had already gone when they happened. A
// finished preview is found again by its request ID; a failed or cancelled one is
// stored nowhere, so without this a repeat would start the whole scan again.
type lostOutcomes struct {
	mu      sync.Mutex
	entries map[string]lostOutcome
}
type lostOutcome struct {
	err error
	at  time.Time
}

func (l *lostOutcomes) get(key string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if entry, found := l.entries[key]; found && time.Since(entry.at) < lostOutcomeLife {
		return entry.err
	}
	return nil
}
func (l *lostOutcomes) put(key string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = map[string]lostOutcome{}
	}
	for old, entry := range l.entries {
		if time.Since(entry.at) >= lostOutcomeLife {
			delete(l.entries, old)
		}
	}
	l.entries[key] = lostOutcome{err: err, at: time.Now()}
}

// planning runs a preview or the planning of a run. The work outlives its request: a
// front proxy drops a quiet request after about a minute, and that must not end the
// work. Repeating the request with the same request ID returns the result, or the
// failure if it failed or was cancelled after the request was gone.
func (s *Server) planning(r *http.Request, p auth.Principal, requestID string, work func(context.Context) (any, error)) (any, error) {
	key := strings.Join([]string{p.CredentialID, r.URL.Path, requestID}, "\n")
	if err := s.lost.get(key); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), engine.PreviewLimit)
	defer cancel()
	value, err := work(ctx)
	if err != nil && r.Context().Err() != nil {
		s.lost.put(key, err)
	}
	return value, err
}
