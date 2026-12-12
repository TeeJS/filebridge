package engine

import (
	"context"
	"regexp"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

type CredentialDraft struct {
	Name      string     `json:"name"`
	Scopes    []string   `json:"scopes"`
	JobIDs    []string   `json:"jobIds"`
	AllJobs   bool       `json:"allJobs"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}
type CredentialResult struct {
	Credential model.Credential `json:"credential"`
	Token      string           `json:"token"`
}

var opaqueID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (e *Engine) Credentials(ctx context.Context, p auth.Principal) ([]model.Credential, error) {
	if err := e.admin(ctx, p); err != nil {
		return nil, err
	}
	return e.Auth.List(ctx)
}
func (e *Engine) CreateCredential(ctx context.Context, p auth.Principal, draft CredentialDraft) (CredentialResult, error) {
	if err := e.admin(ctx, p); err != nil {
		return CredentialResult{}, err
	}
	if len(draft.JobIDs) > 1000 {
		return CredentialResult{}, validation(map[string]string{"jobIds": "Choose at most 1,000 jobs."})
	}
	if (!draft.AllJobs && len(draft.JobIDs) == 0) || (draft.AllJobs && len(draft.JobIDs) != 0) {
		return CredentialResult{}, validation(map[string]string{"jobIds": "Select jobs, or explicitly grant All jobs with an empty selection."})
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, id := range draft.JobIDs {
		if !opaqueID.MatchString(id) {
			return CredentialResult{}, validation(map[string]string{"jobIds": "Choose existing job IDs."})
		}
		row, err := e.State.Get(ctx, "job", id)
		if err != nil || row.State == "deleted" {
			return CredentialResult{}, validation(map[string]string{"jobIds": "A selected job no longer exists."})
		}
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	credential, token, err := e.Auth.Create(ctx, draft.Name, draft.Scopes, ids, draft.ExpiresAt)
	if err != nil {
		return CredentialResult{}, err
	}
	return CredentialResult{Credential: credential, Token: token}, nil
}
func (e *Engine) RevokeCredential(ctx context.Context, p auth.Principal, id string) error {
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	if err := e.Auth.Revoke(ctx, id); err != nil {
		return err
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "run", State: "running", Limit: 100000})
	if err != nil {
		return err
	}
	for _, row := range rows.Items {
		value, err := store.Decode[runRecord](row)
		if err != nil {
			return err
		}
		if value.Principal.CredentialID == id {
			if _, err = e.CancelRun(ctx, p, row.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
