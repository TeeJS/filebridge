package engine

import (
	"cmp"
	"fmt"
	"time"
)

// What a new installation starts with, and how far the owner may go.
const (
	standardScans, standardRuns, standardPreviewHours = 2, 2, 1
	mostAtOnce, mostPreviewHours                      = 10, 24
)

// workLimits says how much FileBridge does at once.
type workLimits struct {
	scans        int // previews of the owner and agents; a scheduled one has a place of its own
	runs         int
	previewHours int
}

// limits reads them from the settings, where zero means never chosen.
func (s settings) limits() workLimits {
	return workLimits{
		scans:        cmp.Or(s.MaxScans, standardScans),
		runs:         cmp.Or(s.MaxRuns, standardRuns),
		previewHours: cmp.Or(s.PreviewHours, standardPreviewHours),
	}
}

func (p ConfigPatch) limitProblems() map[string]string {
	problems := map[string]string{}
	check := func(field string, value *int, most int) {
		if value != nil && (*value < 1 || *value > most) {
			problems[field] = fmt.Sprintf("Enter a whole number from 1 to %d.", most)
		}
	}
	check("maxScans", p.MaxScans, mostAtOnce)
	check("maxRuns", p.MaxRuns, mostAtOnce)
	check("previewHours", p.PreviewHours, mostPreviewHours)
	return problems
}

// setLimits puts the saved limits to use. More room is filled at once; with less, what
// is running finishes and nothing new starts until there is room again.
func (e *Engine) setLimits(limits workLimits) {
	e.mu.Lock()
	e.limits = limits
	e.callPreviews()
	e.mu.Unlock()
	e.signal()
}

func (e *Engine) maxRuns() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.limits.runs
}

// PreviewLimit bounds one preview. A large Drive tree or a long project list takes
// many minutes; the owner can see its progress and cancel it at any time.
func (e *Engine) PreviewLimit() time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	return time.Duration(e.limits.previewHours) * time.Hour
}
