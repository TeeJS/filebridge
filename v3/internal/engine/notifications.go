package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/netguard"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

const notificationKind = "notification"
const notificationLimit = 1000

// Notification bodies deliberately exclude names, paths, URLs and provider errors.
// Event IDs remain unchanged across retries; receivers can deduplicate them.
type notificationEvent struct {
	Schema     int       `json:"schema"`
	ID         string    `json:"eventId"`
	Kind       string    `json:"kind"`
	InstanceID string    `json:"instanceId"`
	OccurredAt time.Time `json:"occurredAt"`
	JobID      string    `json:"jobId,omitempty"`
	ProposalID string    `json:"proposalId,omitempty"`
	RunID      string    `json:"runId,omitempty"`
	AccountID  string    `json:"accountId,omitempty"`
	Message    string    `json:"message"`
}
type notificationRecord struct {
	Event       notificationEvent
	TargetHash  string
	Attempts    int
	NextAttempt time.Time
	ExpiresAt   time.Time
	Outcome     string
}

func notificationURL(raw string) (*url.URL, error) {
	if len(raw) > 4096 || strings.TrimSpace(raw) != raw {
		return nil, errors.New("invalid webhook URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || u.Opaque != "" || u.Hostname() == "" {
		return nil, errors.New("invalid webhook URL")
	}
	if err = (netguard.Policy{Hosts: []string{u.Hostname()}}).ValidateURL(u); err != nil {
		return nil, errors.New("webhook requires public HTTPS on port 443 without user information")
	}
	return u, nil
}
func notificationTarget(raw, revision string) string {
	sum := sha256.Sum256([]byte(raw + "\x00" + revision))
	return hex.EncodeToString(sum[:])
}

// Called in the same transaction as the attention state. A saturated optional
// outbox skips the alert, never the authoritative Inbox transition.
func (e *Engine) enqueueNotification(ctx context.Context, tx *store.Tx, event notificationEvent) error {
	err := e.queueNotification(ctx, tx, event)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("notification_enqueue_failed")
	}
	return nil
}

func (e *Engine) queueNotification(ctx context.Context, tx *store.Tx, event notificationEvent) error {
	if e.notificationEnqueueFault != nil {
		if err := e.notificationEnqueueFault(); err != nil {
			return err
		}
	}
	settingsRow, err := tx.Get(ctx, "settings", "main")
	if err != nil {
		return err
	}
	saved, err := store.Decode[settings](settingsRow)
	if err != nil {
		return err
	}
	if saved.WebhookURL == "" {
		return nil
	}
	if _, err = notificationURL(saved.WebhookURL); err != nil {
		return nil
	}
	if _, err = tx.Get(ctx, notificationKind, event.ID); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	queued, err := tx.Scan(ctx, store.Query{Kind: notificationKind, State: "pending", Limit: 1})
	if err != nil {
		return err
	}
	if queued.Total >= notificationLimit {
		return nil
	}
	event.Schema, event.InstanceID = 1, e.InstanceID
	if event.OccurredAt.IsZero() {
		event.OccurredAt = time.Now().UTC()
	}
	value := notificationRecord{Event: event, TargetHash: notificationTarget(saved.WebhookURL, saved.WebhookRevision), NextAttempt: event.OccurredAt, ExpiresAt: event.OccurredAt.Add(24 * time.Hour)}
	if event.Kind == "approval_required" {
		value.NextAttempt = value.NextAttempt.Add(10 * time.Second)
	}
	r, err := store.Encode(notificationKind, event.ID, value)
	if err != nil {
		return err
	}
	r.State = "pending"
	_, err = tx.Put(ctx, r, 0)
	return err
}

func pruneNotifications(ctx context.Context, tx *store.Tx) error {
	rows, err := tx.Scan(ctx, store.Query{Kind: notificationKind, State: "completed", Limit: 100000})
	if err != nil {
		return err
	}
	for i, r := range rows.Items {
		if i >= notificationLimit-1 || time.Since(r.CreatedAt) > 7*24*time.Hour {
			if err = tx.Delete(ctx, notificationKind, r.ID, r.Version); err != nil {
				return err
			}
		}
	}
	return nil
}

func cancelNotifications(ctx context.Context, tx *store.Tx) error {
	rows, err := tx.Scan(ctx, store.Query{Kind: notificationKind, State: "pending", Limit: 100000})
	if err != nil {
		return err
	}
	if rows.Total > len(rows.Items) {
		return errors.New("notification index needs review")
	}
	for _, row := range rows.Items {
		value, err := store.Decode[notificationRecord](row)
		if err != nil {
			return err
		}
		value.Outcome = "target_changed"
		next, err := store.Encode(notificationKind, row.ID, value)
		if err != nil {
			return err
		}
		next.State = "completed"
		if _, err = tx.Put(ctx, next, row.Version); err != nil {
			return err
		}
	}
	return pruneNotifications(ctx, tx)
}

func (e *Engine) notificationForRun(ctx context.Context, tx *store.Tx, run model.Run) error {
	kind, message := "", ""
	switch run.State {
	case "needs_login":
		kind, message = "sign_in_required", "A job needs sign-in. Check Accounts and Inbox."
	case "failed":
		kind, message = "run_failed", "A job failed. Check History and Inbox."
	case "interrupted":
		kind, message = "run_interrupted", "A job was interrupted. Check History and Inbox."
	default:
		return nil
	}
	return e.enqueueNotification(ctx, tx, notificationEvent{ID: model.RequestKey(kind, run.ID), Kind: kind, JobID: run.JobID, RunID: run.ID, Message: message})
}

func notificationRelevant(ctx context.Context, tx *store.Tx, event notificationEvent, now time.Time) (bool, error) {
	kind, id := "", ""
	switch event.Kind {
	case "approval_required":
		kind, id = "proposal", event.ProposalID
	case "sign_in_required":
		if event.RunID == "" {
			kind, id = "account", event.AccountID
		} else {
			kind, id = "run", event.RunID
		}
	case "run_failed", "run_interrupted":
		kind, id = "run", event.RunID
	default:
		return false, nil
	}
	row, err := tx.Get(ctx, kind, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if kind == "proposal" {
		value, err := store.Decode[proposalRecord](row)
		if err != nil {
			return false, err
		}
		if effectiveProposal(value.View, now).Status != "pending" {
			return false, nil
		}
		jobRow, err := tx.Get(ctx, "job", value.View.JobID)
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		job, err := store.Decode[jobRecord](jobRow)
		return err == nil && jobRow.State != "deleted" && job.View.Revision == value.View.ExpectedRevision, err
	}
	wanted := "needs_login"
	if event.Kind == "run_failed" {
		wanted = "failed"
	}
	if event.Kind == "run_interrupted" {
		wanted = "interrupted"
	}
	return row.State == wanted, nil
}

// The mutex also guards webhook replacement/disable. Once PatchConfig returns,
// no previous destination can still have an active send in this process.
func (e *Engine) sendNotification(ctx context.Context, raw string, event notificationEvent) error {
	u, err := notificationURL(raw)
	if err != nil {
		return fail("unavailable", "Save a public HTTPS webhook address in Settings.")
	}
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(bounded, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return fail("unavailable", "The notification request could not be prepared.")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "FileBridge/3")
	request.Header.Set("X-FileBridge-Event-ID", event.ID)
	client := netguard.NewClient(netguard.Policy{Hosts: []string{u.Hostname()}})
	if e.notificationHTTP != nil {
		copied := *e.notificationHTTP
		client = &copied
	}
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return fail("unavailable", "The notification could not be delivered. Check the address and network, then retry.")
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1024))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fail("unavailable", "The webhook refused the notification. Check its receiver configuration; redirects are refused.")
	}
	return nil
}

func (e *Engine) TestNotification(ctx context.Context, p auth.Principal) error {
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	e.notificationMu.Lock()
	defer e.notificationMu.Unlock()
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	saved, err := e.settings(ctx)
	if err != nil {
		return err
	}
	if saved.WebhookURL == "" {
		return fail("unavailable", "Save a notification address in Settings first.")
	}
	// A durable cooldown includes failed attempts and survives engine restarts.
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		owner, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if owner.Role != "admin" {
			return auth.ErrForbidden
		}
		row, err := tx.Get(ctx, "notification_control", "test")
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil && time.Since(row.CreatedAt) < time.Minute {
			return fail("unavailable", "Wait one minute before sending another test.")
		}
		if err == nil {
			if err = tx.Delete(ctx, row.Kind, row.ID, row.Version); err != nil {
				return err
			}
		}
		next, err := store.Encode("notification_control", "test", struct{}{})
		if err != nil {
			return err
		}
		_, err = tx.Put(ctx, next, 0)
		return err
	})
	if err != nil {
		return err
	}
	return e.sendNotification(ctx, saved.WebhookURL, notificationEvent{Schema: 1, ID: model.ID(), Kind: "test", InstanceID: e.InstanceID, OccurredAt: time.Now().UTC(), Message: "FileBridge test notification. No job was approved or started."})
}

func (e *Engine) notificationLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		e.deliverNotifications(ctx, time.Now().UTC())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (e *Engine) deliverNotifications(ctx context.Context, now time.Time) {
	rows, err := e.State.Scan(ctx, store.Query{Kind: notificationKind, State: "pending", Limit: notificationLimit})
	if err != nil {
		return
	}
	// Oldest first so a busy installation does not starve earlier alerts.
	handled := 0
	for i := len(rows.Items) - 1; i >= 0 && ctx.Err() == nil && handled < 20; i-- {
		value, decodeErr := store.Decode[notificationRecord](rows.Items[i])
		if decodeErr == nil && now.Before(value.NextAttempt) && now.Before(value.ExpiresAt) && value.Attempts < 5 {
			continue
		}
		e.deliverNotification(ctx, rows.Items[i].ID, now)
		handled++
	}
	e.pruneNotificationHistory(ctx)
}

func (e *Engine) pruneNotificationHistory(ctx context.Context) {
	rows, err := e.State.Scan(ctx, store.Query{Kind: notificationKind, State: "completed", Limit: notificationLimit + 1})
	if err != nil || len(rows.Items) == 0 {
		return
	}
	if rows.Total > notificationLimit || time.Since(rows.Items[len(rows.Items)-1].CreatedAt) > 7*24*time.Hour {
		_ = e.State.Update(ctx, func(tx *store.Tx) error { return pruneNotifications(ctx, tx) })
	}
}
func (e *Engine) deliverNotification(ctx context.Context, id string, now time.Time) {
	e.notificationMu.Lock()
	defer e.notificationMu.Unlock()
	if current := time.Now().UTC(); current.After(now) {
		now = current
	}
	var value notificationRecord
	var target string
	var version int64
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := tx.Get(ctx, notificationKind, id)
		if err != nil {
			return err
		}
		value, err = store.Decode[notificationRecord](row)
		if row.State != "pending" {
			return nil
		}
		if err != nil {
			value = notificationRecord{Outcome: "unreadable"}
		}
		settingsRow, err := tx.Get(ctx, "settings", "main")
		if err != nil {
			return err
		}
		saved, err := store.Decode[settings](settingsRow)
		if err != nil {
			return err
		}
		nextState := "pending"
		if value.Outcome == "unreadable" {
			nextState = "completed"
		} else if saved.WebhookURL == "" || notificationTarget(saved.WebhookURL, saved.WebhookRevision) != value.TargetHash {
			nextState, value.Outcome = "completed", "target_changed"
		} else if !now.Before(value.ExpiresAt) || value.Attempts >= 5 {
			nextState, value.Outcome = "completed", "exhausted"
		} else if now.Before(value.NextAttempt) {
			return nil
		} else {
			relevant, relevanceErr := notificationRelevant(ctx, tx, value.Event, now)
			if relevanceErr != nil {
				nextState, value.Outcome = "completed", "attention_unreadable"
			} else if !relevant {
				nextState, value.Outcome = "completed", "resolved"
			} else {
				target = saved.WebhookURL
				value.Attempts++
				delays := []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour, time.Hour}
				value.NextAttempt = now.Add(delays[value.Attempts-1])
			}
		}
		next, err := store.Encode(notificationKind, id, value)
		if err != nil {
			return err
		}
		next.State = nextState
		version, err = tx.Put(ctx, next, row.Version)
		return err
	})
	if err != nil || target == "" {
		return
	}
	if err = e.sendNotification(ctx, target, value.Event); err != nil {
		return
	}
	// A crash after receiver acceptance and before this commit can retry the same
	// event. Retries are bounded; delivery is not guaranteed and may duplicate.
	_ = e.State.Update(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		row, err := tx.Get(context.WithoutCancel(ctx), notificationKind, id)
		if err != nil {
			return err
		}
		if row.Version != version || row.State != "pending" {
			return store.ErrConflict
		}
		value.Outcome = "delivered"
		next, err := store.Encode(notificationKind, id, value)
		if err != nil {
			return err
		}
		next.State = "completed"
		if _, err = tx.Put(context.WithoutCancel(ctx), next, row.Version); err != nil {
			return err
		}
		return nil
	})
}
