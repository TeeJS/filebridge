package engine

import (
	"context"
	"errors"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/schedule"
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
	case "job", "preview":
		scope, kind = "jobs:read", "job"
	case "run":
		scope, kind = "runs:read", "run"
	case "proposal":
		scope, kind = "proposals:read", "proposal"
	case "account":
		if !current.HasScope("accounts:read") {
			return false
		}
		if current.Role == "admin" {
			return true
		}
		allowed, err := e.permittedSources(ctx, current, "accounts:read")
		return err == nil && allowed[change.ID]
	case "settings":
		return current.HasScope("jobs:read")
	case "recovery", "inbox":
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
	allowed, err := e.permittedSources(ctx, p, "jobs:read")
	if err != nil {
		return nil, err
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "rule", Limit: 10000})
	if err != nil {
		return nil, err
	}
	out := []model.SiteRule{}
	for _, row := range rows.Items {
		if p.Role != "admin" && !allowed[row.ID] {
			continue
		}
		value, err := store.Decode[struct{ View model.SiteRule }](row)
		if err != nil {
			return nil, err
		}
		out = append(out, value.View)
	}
	return out, nil
}

// Source status follows the credential's job restriction, including when it has
// accounts:read without jobs:read. Unused provider configuration remains owner-only.
func (e *Engine) permittedSources(ctx context.Context, p auth.Principal, scope string) (map[string]bool, error) {
	out := map[string]bool{}
	if p.Role == "admin" {
		return out, nil
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "job", ExcludeStates: []string{"deleted"}, Limit: 100000})
	if err != nil {
		return nil, err
	}
	if rows.Total > len(rows.Items) {
		return nil, fail("unavailable", "Job index exceeds this installation's supported limit.")
	}
	for _, row := range rows.Items {
		if !p.Can(scope, row.ID) {
			continue
		}
		job, err := store.Decode[jobRecord](row)
		if err != nil {
			return nil, err
		}
		if job.View.Provider != "web" || job.View.Web != nil {
			out[sourceAccount(job.View.JobDraft)] = true
		}
	}
	return out, nil
}
func (e *Engine) latestRun(ctx context.Context, job model.Job) (model.Job, error) {
	if job.Enabled && job.Schedule.Kind != schedule.KindManual {
		jobRow, err := e.State.Get(ctx, "job", job.ID)
		if err != nil {
			return job, err
		}
		record, err := store.Decode[jobRecord](jobRow)
		if err != nil {
			return job, err
		}
		saved, err := e.settings(ctx)
		if err != nil {
			return job, err
		}
		if record.OwnerID == e.InstanceID && !saved.SchedulesPaused {
			next, ok, err := schedule.NextAfter(job.Schedule, record.ScheduleAnchor, time.Now())
			if err != nil {
				return job, err
			}
			if ok {
				job.NextRunAt = &next
			}
		}
	}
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
	if job.Provider != "web" {
		row, err := e.State.Get(ctx, "account", sourceAccount(job.JobDraft))
		if errors.Is(err, store.ErrNotFound) {
			job.NeedsLogin = true
		} else if err != nil {
			return job, err
		} else {
			account, err := store.Decode[googleAccount](row)
			if err != nil {
				return job, err
			}
			job.NeedsLogin = account.View.State != "connected" || (account.Token == nil && job.Provider != "unc")
		}
	}
	if job.Provider == "web" && job.Web != nil {
		row, err := e.State.Get(ctx, "account", job.Web.RuleID)
		if errors.Is(err, store.ErrNotFound) {
			job.NeedsLogin = true
		} else if err != nil {
			return job, err
		} else {
			account, err := store.Decode[struct{ View model.Account }](row)
			if err != nil {
				return job, err
			}
			job.NeedsLogin = account.View.State != "connected"
		}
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
