package engine

import (
	"context"
	"encoding/hex"
	"errors"
	"math"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

const restoredStateFault = "State was restored from a backup; review current storage and create fresh authorization."

var restoreIndexLimit = 100000 // A smaller test limit exercises capacity without a huge fixture.

type RestoreReport struct {
	InstanceID                                            string
	At                                                    time.Time
	Jobs, Proposals, Runs, Intents, Credentials, Accounts int
}

// PrepareRestoredState is an offline CLI primitive for a private staging store.
// It opens no engine, root, provider, profile or network connection. There is no
// REST/MCP route to it. The caller owns the stopped installation, verified backup,
// existing key, exclusive target lock and restore.pending interlock.
func PrepareRestoredState(ctx context.Context, state *store.Store, expectedInstance, digest string, backupCreated time.Time) (RestoreReport, error) {
	report := RestoreReport{At: time.Now().UTC()}
	restoredAt := report.At
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != 32 || backupCreated.IsZero() {
		return report, errors.New("verified backup metadata is required before restoring state")
	}
	err = state.Update(ctx, func(tx *store.Tx) error {
		report = RestoreReport{At: restoredAt}
		row, err := tx.Get(ctx, "settings", "main")
		if err != nil {
			return err
		}
		value, err := store.Decode[settings](row)
		if err != nil {
			return err
		}
		if value.InstanceID == "" || value.InstanceID != expectedInstance || len(value.SchedulerSecret) < 32 {
			return errors.New("backup installation identity does not match its state")
		}
		report.InstanceID = value.InstanceID
		value.SchedulesPaused, value.WebhookURL, value.WebhookRevision = true, "", model.ID()
		if err = putRestoredRecord(ctx, tx, row, value, row.State); err != nil {
			return err
		}
		jobs, err := restoreRows(ctx, tx, "job", "deleted")
		if err != nil {
			return err
		}
		for _, row := range jobs {
			job, err := store.Decode[jobRecord](row)
			if err != nil {
				return err
			}
			if job.View.Revision < 1 || job.View.Revision == math.MaxInt64 {
				return errors.New("job revision cannot be advanced safely during restore")
			}
			job.View.Revision++
			job.View.Enabled, job.View.Authority = false, "approval"
			job.ScheduleAnchor, job.View.UpdatedAt, job.View.NextRunAt = report.At, report.At, nil
			if err = putRestoredRecord(ctx, tx, row, job, "disabled"); err != nil {
				return err
			}
			report.Jobs++
		}
		proposals, err := restoreRows(ctx, tx, "proposal", "applied", "stale", "rejected")
		if err != nil {
			return err
		}
		for _, row := range proposals {
			value, err := store.Decode[proposalRecord](row)
			if err != nil {
				return err
			}
			if err = dropPlan(ctx, tx, row.ID); err != nil {
				return err
			}
			value.PlanDropped, value.View.Status, value.View.StaleReason = true, "stale", restoredStateFault
			if err = putRestoredRecord(ctx, tx, row, value, "stale"); err != nil {
				return err
			}
			report.Proposals++
		}
		for _, state := range []string{"queued", "running"} {
			runs, err := restoreStateRows(ctx, tx, "run", state)
			if err != nil {
				return err
			}
			for _, row := range runs {
				value, err := store.Decode[runRecord](row)
				if err != nil {
					return err
				}
				value.View.State, value.View.Error, value.View.Progress, value.View.FinishedAt = "interrupted", restoredStateFault, nil, &report.At
				if err = putRestoredRecord(ctx, tx, row, value, "interrupted"); err != nil {
					return err
				}
				report.Runs++
			}
		}
		intents, err := restoreRows(ctx, tx, "intent", "cleaned", "needs_review", "reviewed")
		if err != nil {
			return err
		}
		for _, row := range intents {
			value, err := store.Decode[transfer.Intent](row)
			if err != nil {
				return err
			}
			value.State, value.Fault, value.UpdatedAt = "needs_review", restoredStateFault, report.At
			if err = putRestoredRecord(ctx, tx, row, value, "needs_review"); err != nil {
				return err
			}
			report.Intents++
		}
		claims, err := restoreStateRows(ctx, tx, "schedule_claim", "pending")
		if err != nil {
			return err
		}
		for _, row := range claims {
			row.State = "cancelled"
			if _, err = tx.Put(ctx, row, row.Version); err != nil {
				return err
			}
		}
		credentials, err := restoreRows(ctx, tx, "credential", "revoked")
		if err != nil {
			return err
		}
		for _, row := range credentials {
			value, err := store.Decode[struct {
				View model.Credential `json:"view"`
				Hash string           `json:"hash"`
			}](row)
			if err != nil {
				return err
			}
			value.View.Revoked, value.Hash = true, ""
			if err = putRestoredRecord(ctx, tx, row, value, "revoked"); err != nil {
				return err
			}
			report.Credentials++
		}
		accounts, err := restoreRows(ctx, tx, "account")
		if err != nil {
			return err
		}
		for _, row := range accounts {
			var account model.Account
			var google googleAccount
			if row.ID == "google" || row.ID == oneDriveID {
				value, err := store.Decode[googleAccount](row)
				if err != nil {
					return err
				}
				account = value.View
				google = value
			} else {
				value, err := store.Decode[struct{ View model.Account }](row)
				if err != nil {
					return err
				}
				account = value.View
			}
			account.State, account.Message, account.LastCheckedAt = "needs_login", "State was restored. Verify client settings and sign in again.", &report.At
			if row.ID == "google" || row.ID == oneDriveID {
				google.View, google.Token = account, nil
				if err = putRestoredRecord(ctx, tx, row, google, "needs_login"); err != nil {
					return err
				}
			} else {
				// Web auth lives in separately managed worker profiles, not this state.
				if err = putRestoredRecord(ctx, tx, row, struct{ View model.Account }{account}, "needs_login"); err != nil {
					return err
				}
			}
			report.Accounts++
		}
		clients, err := restoreRows(ctx, tx, "google_config")
		if err != nil {
			return err
		}
		microsoft, err := restoreRows(ctx, tx, oneDriveConfigKind)
		if err != nil {
			return err
		}
		for _, row := range append(clients, microsoft...) {
			value, err := store.Decode[googleSettings](row)
			if err != nil {
				return err
			}
			value.ClientSecret = ""
			if err = putRestoredRecord(ctx, tx, row, value, row.State); err != nil {
				return err
			}
		}
		for _, kind := range []string{"schedule_cursor", "oauth_state", "web_login", "owner_session", notificationKind, "notification_control"} {
			rows, err := restoreRows(ctx, tx, kind)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if err = tx.Delete(ctx, kind, row.ID, row.Version); err != nil {
					return err
				}
			}
		}
		audit, err := store.Encode("restore_audit", model.ID(), struct {
			BackupSHA256    string
			BackupCreatedAt time.Time
			Report          RestoreReport
		}{digest, backupCreated, report})
		if err != nil {
			return err
		}
		audit.State = "restored"
		if _, err = tx.Put(ctx, audit, 0); err != nil {
			return err
		}
		return tx.ActivateRestoredSnapshot(ctx)
	})
	return report, err
}

func restoreRows(ctx context.Context, tx *store.Tx, kind string, exclude ...string) ([]store.Record, error) {
	return restoreQueryRows(ctx, tx, store.Query{Kind: kind, ExcludeStates: exclude})
}

func restoreStateRows(ctx context.Context, tx *store.Tx, kind, state string) ([]store.Record, error) {
	return restoreQueryRows(ctx, tx, store.Query{Kind: kind, State: state})
}

func restoreQueryRows(ctx context.Context, tx *store.Tx, query store.Query) ([]store.Record, error) {
	query.Limit = restoreIndexLimit
	rows, err := tx.Scan(ctx, query)
	if err != nil {
		return nil, err
	}
	if rows.Total > len(rows.Items) {
		return nil, errors.New("state index exceeds the supported restore limit")
	}
	return rows.Items, nil
}
func putRestoredRecord(ctx context.Context, tx *store.Tx, old store.Record, value any, state string) error {
	next, err := store.Encode(old.Kind, old.ID, value)
	if err != nil {
		return err
	}
	next.JobID, next.State = old.JobID, state
	_, err = tx.Put(ctx, next, old.Version)
	return err
}
