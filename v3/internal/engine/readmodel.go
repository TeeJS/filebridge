package engine

import (
	"context"
	"errors"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// EventVisible is applied before an SSE event is serialized, including events
// whose publisher only knows a run/proposal ID. No cross-job identifiers escape.
func (e *Engine) EventVisible(ctx context.Context, p auth.Principal, change events.Change) bool {
	current, err := e.Auth.Revalidate(ctx, p)
	if err != nil {
		return false
	}
	scope, kind := "", ""
	switch change.Kind {
	case "resync":
		return current.HasScope("jobs:read") || current.HasScope("runs:read") || current.HasScope("proposals:read") || current.HasScope("accounts:read")
	case "job":
		scope, kind = "jobs:read", "job"
	case "run":
		scope, kind = "runs:read", "run"
	case "proposal":
		scope, kind = "proposals:read", "proposal"
	case "account":
		return current.HasScope("accounts:read")
	case "settings":
		return current.HasScope("jobs:read")
	case "recovery":
		return current.Role == "admin"
	default:
		return false
	}
	jobID := change.JobID
	if jobID == "" {
		if kind == "job" {
			jobID = change.ID
		} else if change.ID != "" {
			row, err := e.State.Get(ctx, kind, change.ID)
			if err != nil {
				return false
			}
			jobID = row.JobID
		}
	}
	return current.Can(scope, jobID)
}
func (e *Engine) Rules(ctx context.Context, p auth.Principal) ([]model.SiteRule, error) {
	if err := e.requireList(ctx, p, "jobs:read", ""); err != nil {
		return nil, err
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "rule", Limit: 10000})
	if err != nil {
		return nil, err
	}
	out := []model.SiteRule{}
	for _, row := range rows.Items {
		value, err := store.Decode[struct{ View model.SiteRule }](row)
		if err != nil {
			return nil, err
		}
		out = append(out, value.View)
	}
	return out, nil
}
func (e *Engine) latestRun(ctx context.Context, job model.Job) (model.Job, error) {
	rows, err := e.State.Scan(ctx, store.Query{Kind: "run", JobID: job.ID, Limit: 1})
	if err != nil {
		return job, err
	}
	if len(rows.Items) > 0 {
		value, err := store.Decode[runRecord](rows.Items[0])
		if err != nil {
			return job, err
		}
		job.LastRun = &value.View
		job.NeedsLogin = value.View.State == "needs_login"
	}
	return job, nil
}
func (e *Engine) RuleDefinition(ctx context.Context, p auth.Principal, id string) (any, error) {
	if err := e.admin(ctx, p); err != nil {
		return nil, err
	}
	r, err := e.State.Get(ctx, "rule", id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	value, err := store.Decode[struct{ Definition any }](r)
	return value.Definition, err
}
