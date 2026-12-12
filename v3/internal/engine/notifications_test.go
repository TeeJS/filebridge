package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func saveTestWebhook(t *testing.T, e *Engine, p auth.Principal, raw string) {
	t.Helper()
	if _, err := e.PatchConfig(context.Background(), p, ConfigPatch{WebhookURL: &raw}); err != nil {
		t.Fatal(err)
	}
}
func queuedNotification(t *testing.T, e *Engine, id string) notificationRecord {
	t.Helper()
	r, err := e.State.Get(context.Background(), notificationKind, id)
	if err != nil {
		t.Fatal(err)
	}
	v, err := store.Decode[notificationRecord](r)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func putTestAlert(t *testing.T, e *Engine, id string) {
	t.Helper()
	if err := e.State.Update(context.Background(), func(tx *store.Tx) error {
		runID := "run-" + id
		r, _ := store.Encode("run", runID, runRecord{View: model.Run{ID: runID, State: "failed"}})
		r.State = "failed"
		if _, err := tx.Put(context.Background(), r, 0); err != nil {
			return err
		}
		return e.enqueueNotification(context.Background(), tx, notificationEvent{ID: id, Kind: "run_failed", RunID: runID, Message: "A job failed. Check History and Inbox."})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationURLIsPublicHTTPSAndWriteOnly(t *testing.T) {
	e, p := testEngine(t)
	for _, raw := range []string{"http://example.com/hook", "https://127.0.0.1/hook", "https://[::1]/", "https://192.168.1.1/", "https://example.com:8443/", "https://user:secret@example.com/", "https://example.com/path#secret", " https://example.com/", strings.Repeat("a", 4097)} {
		if _, err := e.PatchConfig(context.Background(), p, ConfigPatch{WebhookURL: &raw}); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("invalid URL accepted or leaked: %q %v", raw, err)
		}
	}
	secret := "https://example.com/webhook/private-token?key=another-secret"
	saveTestWebhook(t, e, p, secret)
	cfg, err := e.Config(context.Background(), p)
	if err != nil || !cfg.WebhookConfigured {
		t.Fatal(cfg, err)
	}
	body, _ := json.Marshal(cfg)
	if strings.Contains(string(body), "private-token") || strings.Contains(string(body), "another-secret") {
		t.Fatal("URL leaked in config")
	}
	_, token, err := e.Auth.Create(context.Background(), "reader", []string{"jobs:read"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	reader, _ := e.Auth.Authenticate(context.Background(), "Bearer "+token)
	if err = e.TestNotification(context.Background(), reader); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("reader sent notification", err)
	}
	if _, err = e.PatchConfig(context.Background(), reader, ConfigPatch{WebhookURL: &secret}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("reader changed webhook", err)
	}
}

func TestNotificationOutboxRetriesStableRedactedEventWithoutAuthority(t *testing.T) {
	e, p, job, source := setupRun(t, false)
	saveTestWebhook(t, e, p, "https://example.com/private-token")
	var events []notificationEvent
	failDelivery := true
	e.notificationHTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected request headers", r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		for _, secret := range []string{job.Name, job.SourceURL, "models", source.file.Name, "private-token"} {
			if strings.Contains(string(body), secret) {
				t.Error("payload leaked", secret)
			}
		}
		var event notificationEvent
		if err := json.Unmarshal(body, &event); err != nil {
			t.Error(err)
		}
		if r.Header.Get("X-FileBridge-Event-ID") != event.ID {
			t.Error("missing deduplication ID")
		}
		events = append(events, event)
		if failDelivery {
			return nil, errors.New("https://example.com/private-token response secret")
		}
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("private response")), Header: http.Header{}}, nil
	})}
	request := model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "notify-preview"}
	proposal, err := e.Preview(context.Background(), p, job.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Preview(context.Background(), p, job.ID, request); err != nil {
		t.Fatal(err)
	}
	id := model.RequestKey("approval_required", proposal.ID)
	alert := queuedNotification(t, e, id)
	if alert.Attempts != 0 || alert.Event.ProposalID != proposal.ID {
		t.Fatal(alert)
	}
	e.deliverNotifications(context.Background(), alert.NextAttempt)
	alert = queuedNotification(t, e, id)
	if alert.Attempts != 1 {
		t.Fatal("attempt not committed before send", alert)
	}
	e.deliverNotifications(context.Background(), alert.NextAttempt.Add(-time.Second))
	if len(events) != 1 {
		t.Fatal("retry ignored backoff")
	}
	failDelivery = false
	e.deliverNotifications(context.Background(), alert.NextAttempt)
	r, _ := e.State.Get(context.Background(), notificationKind, id)
	if r.State != "completed" || queuedNotification(t, e, id).Outcome != "delivered" || len(events) != 2 || events[0].ID != events[1].ID {
		t.Fatal("delivery was not stable/completed", r.State, events)
	}
	saved, _ := e.State.Get(context.Background(), "proposal", proposal.ID)
	v, _ := store.Decode[proposalRecord](saved)
	if v.View.Status != "pending" || source.opens != 0 {
		t.Fatal("notification changed work authority")
	}
	if _, err = e.DecideProposal(context.Background(), p, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	run, err := e.ApplyProposal(context.Background(), p, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.finish(context.Background(), run.ID, "failed", "private provider error with a paid URL"); err != nil {
		t.Fatal(err)
	}
	failed := queuedNotification(t, e, model.RequestKey("run_failed", run.ID))
	if failed.Event.RunID != run.ID || strings.Contains(failed.Event.Message, "private") {
		t.Fatal(failed)
	}
}

func TestNotificationReplacementDisableAndRetryLimits(t *testing.T) {
	e, p := testEngine(t)
	ctx := context.Background()
	a, b := "https://example.com/one", "https://example.com/two"
	saveTestWebhook(t, e, p, a)
	putTestAlert(t, e, "old")
	saveTestWebhook(t, e, p, b)
	saveTestWebhook(t, e, p, a)
	var sends int
	e.notificationHTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sends++
		return nil, errors.New("failed with a secret URL")
	})}
	e.deliverNotifications(ctx, time.Now())
	if sends != 0 || queuedNotification(t, e, "old").Outcome != "target_changed" {
		t.Fatal("A-B-A resurrected an old target")
	}
	putTestAlert(t, e, "retry")
	for i := 0; i < 7; i++ {
		n := queuedNotification(t, e, "retry")
		e.deliverNotifications(ctx, n.NextAttempt)
	}
	if sends != 5 || queuedNotification(t, e, "retry").Outcome != "exhausted" {
		t.Fatal("unbounded retries", sends)
	}
	putTestAlert(t, e, "expired")
	n := queuedNotification(t, e, "expired")
	e.deliverNotifications(ctx, n.ExpiresAt)
	if sends != 5 || queuedNotification(t, e, "expired").Outcome != "exhausted" {
		t.Fatal("expired event sent")
	}
	putTestAlert(t, e, "disabled")
	saveTestWebhook(t, e, p, "")
	e.deliverNotifications(ctx, time.Now())
	if sends != 5 || queuedNotification(t, e, "disabled").Outcome != "target_changed" {
		t.Fatal("disabled target sent")
	}
}

func TestNotificationTestCooldownPersistsAndErrorsStayFixed(t *testing.T) {
	e, p := testEngine(t)
	saveTestWebhook(t, e, p, "https://example.com/private-hook-token")
	var sends int
	e.notificationHTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		sends++
		return nil, errors.New("private-hook-token from provider")
	})}
	err := e.TestNotification(context.Background(), p)
	if err == nil || strings.Contains(err.Error(), "private-hook-token") {
		t.Fatal("transport error leaked", err)
	}
	// A fresh engine sharing the existing database must see the cooldown too.
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	options := e.Options
	options.ManagementToken = strings.Repeat("a", 64)
	next, err := New(context.Background(), e.State, options)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	next.notificationHTTP = e.notificationHTTP
	if err = next.TestNotification(context.Background(), p); err == nil || !strings.Contains(err.Error(), "one minute") || sends != 1 {
		t.Fatal("cooldown lost across restart", err, sends)
	}
}

func TestNotificationRedirectNeverReposts(t *testing.T) {
	e, p := testEngine(t)
	saveTestWebhook(t, e, p, "https://example.com/start")
	var calls int
	// The injected transport returns an actual redirect response to http.Client.
	e.notificationHTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 307, Header: http.Header{"Location": []string{"https://example.com/other-private-path"}}, Body: io.NopCloser(strings.NewReader("secret response"))}, nil
	})}
	if err := e.TestNotification(context.Background(), p); err == nil || calls != 1 {
		t.Fatal("redirect accepted or followed", err, calls)
	}
}

func TestNotificationConfigWaitsForActiveSend(t *testing.T) {
	e, p := testEngine(t)
	saveTestWebhook(t, e, p, "https://example.com/old")
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	e.notificationHTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	sent := make(chan error, 1)
	go func() { sent <- e.TestNotification(context.Background(), p) }()
	<-started
	patched := make(chan error, 1)
	go func() {
		empty := ""
		_, err := e.PatchConfig(context.Background(), p, ConfigPatch{WebhookURL: &empty})
		patched <- err
	}()
	select {
	case err := <-patched:
		close(release)
		t.Fatal("disable returned during an old send", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if err := <-patched; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("unexpected sends")
	}
}

func TestNotificationOutboxSaturationKeepsWorkAndRetentionBounded(t *testing.T) {
	e, p := testEngine(t)
	saveTestWebhook(t, e, p, "https://example.com/hook")
	ctx := context.Background()
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		for i := 0; i < notificationLimit; i++ {
			r, _ := store.Encode(notificationKind, fmt.Sprintf("pending-%04d", i), notificationRecord{})
			r.State = "pending"
			if _, err := tx.Put(ctx, r, 0); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		if err := e.enqueueNotification(ctx, tx, notificationEvent{ID: "overflow"}); err != nil {
			return err
		}
		r, _ := store.Encode("work_fixture", "committed", struct{}{})
		_, err := tx.Put(ctx, r, 0)
		return err
	})
	if err != nil {
		t.Fatal("saturated outbox blocked state", err)
	}
	if _, err = e.State.Get(ctx, "work_fixture", "committed"); err != nil {
		t.Fatal(err)
	}
	if _, err = e.State.Get(ctx, notificationKind, "overflow"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("queue exceeded bound", err)
	}
	saveTestWebhook(t, e, p, "")
	rows, err := e.State.Scan(ctx, store.Query{Kind: notificationKind, Limit: 100000})
	if err != nil || rows.Total > notificationLimit {
		t.Fatal("retention exceeded bound", rows.Total, err)
	}
}

func TestNotificationPublicClientRefusesLocalDNSWithoutCallingReceiver(t *testing.T) {
	e, p := testEngine(t)
	var hits atomic.Int32
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer receiver.Close()
	saveTestWebhook(t, e, p, "https://localhost/webhook")
	if err := e.TestNotification(context.Background(), p); err == nil || hits.Load() != 0 {
		t.Fatal("private DNS allowed", err)
	}
}

func TestNotificationDropsResolvedApprovalAndAccountAlerts(t *testing.T) {
	e, p, job, _ := setupRun(t, false)
	saveTestWebhook(t, e, p, "https://example.com/hook")
	proposal, err := e.Preview(context.Background(), p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "resolved"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.DecideProposal(context.Background(), p, proposal.ID, false); err != nil {
		t.Fatal(err)
	}
	if err = e.webAccount(context.Background(), "fixture-rule", "Private site name", "needs_login"); err != nil {
		t.Fatal(err)
	}
	if err = e.webAccount(context.Background(), "fixture-rule", "Private site name", "connected"); err != nil {
		t.Fatal(err)
	}
	var calls int
	e.notificationHTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("must not send") })}
	e.deliverNotifications(context.Background(), time.Now().Add(11*time.Second))
	rows, err := e.State.Scan(context.Background(), store.Query{Kind: notificationKind, Limit: 100})
	if err != nil || rows.Total != 2 || calls != 0 {
		t.Fatal("resolved events sent", rows.Total, calls, err)
	}
	for _, row := range rows.Items {
		v, _ := store.Decode[notificationRecord](row)
		if row.State != "completed" || v.Outcome != "resolved" {
			t.Fatal(row.State, v)
		}
	}
}

func TestNotificationAutonomousPreviewNeedsNoApprovalAlert(t *testing.T) {
	e, p, job, _ := setupRun(t, true)
	saveTestWebhook(t, e, p, "https://example.com/hook")
	if _, err := e.Preview(context.Background(), p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "autonomous-alert"}); err != nil {
		t.Fatal(err)
	}
	rows, err := e.State.Scan(context.Background(), store.Query{Kind: notificationKind, Limit: 1})
	if err != nil || rows.Total != 0 {
		t.Fatal("autonomous preview emitted approval alert", rows.Total, err)
	}
}

func TestNotificationEnqueueFailureCannotVetoWork(t *testing.T) {
	e, p, job, _ := setupRun(t, false)
	saveTestWebhook(t, e, p, "https://example.com/hook")
	e.notificationEnqueueFault = func() error { return errors.New("private optional notification failure") }
	proposal, err := e.Preview(context.Background(), p, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "outbox-fault"})
	if err != nil {
		t.Fatal("outbox vetoed preview", err)
	}
	if _, err = e.DecideProposal(context.Background(), p, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	run, err := e.ApplyProposal(context.Background(), p, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.finish(context.Background(), run.ID, "failed", "source failed"); err != nil {
		t.Fatal("outbox vetoed finish", err)
	}
	finished, err := e.GetRun(context.Background(), p, run.ID, 0, 10)
	if err != nil || finished.State != "failed" {
		t.Fatal(finished.State, err)
	}
	if err = e.webAccount(context.Background(), "fixture-rule", "Private label", "needs_login"); err != nil {
		t.Fatal("outbox vetoed account", err)
	}
	account, _ := e.State.Get(context.Background(), "account", "fixture-rule")
	if account.State != "needs_login" {
		t.Fatal("account transition did not commit")
	}
}

func TestNotificationRevisionFenceSurvivesOptionalCancellationFailure(t *testing.T) {
	e, p := testEngine(t)
	saveTestWebhook(t, e, p, "https://example.com/a")
	putTestAlert(t, e, "old-target")
	if err := e.State.Update(context.Background(), func(tx *store.Tx) error {
		r, _ := store.Encode(notificationKind, "bad-outbox", map[string]any{"Event": "invalid type"})
		r.State = "pending"
		_, err := tx.Put(context.Background(), r, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Optional cancellation encounters the malformed newest row before the old one.
	saveTestWebhook(t, e, p, "https://example.com/b")
	saveTestWebhook(t, e, p, "https://example.com/a")
	var calls int
	e.notificationHTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("must not send") })}
	e.deliverNotifications(context.Background(), time.Now())
	if calls != 0 || queuedNotification(t, e, "old-target").Outcome != "target_changed" {
		t.Fatal("old target sent after failed cleanup", calls)
	}
	if queuedNotification(t, e, "bad-outbox").Outcome != "unreadable" {
		t.Fatal("bad optional row did not retire")
	}
	saveTestWebhook(t, e, p, "")
}

func TestNotificationDispatchSkipsFutureRowsAndCapsDueBatch(t *testing.T) {
	e, p := testEngine(t)
	saveTestWebhook(t, e, p, "https://example.com/hook")
	for i := 0; i < 25; i++ {
		putTestAlert(t, e, fmt.Sprintf("batch-%02d", i))
	}
	var calls int
	e.notificationHTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("offline") })}
	e.deliverNotifications(context.Background(), time.Now().Add(time.Second))
	if calls != 20 {
		t.Fatal("batch cap ignored", calls)
	}
	first, _ := e.State.Get(context.Background(), notificationKind, "batch-00")
	e.deliverNotifications(context.Background(), time.Now().Add(2*time.Second))
	after, _ := e.State.Get(context.Background(), notificationKind, "batch-00")
	if calls != 25 || first.Version != after.Version {
		t.Fatal("future row changed or due row starved", calls, first.Version, after.Version)
	}
}

func TestNotificationGoogleInvalidGrantTransitionAndOptionalFailure(t *testing.T) {
	for _, brokenOutbox := range []bool{false, true} {
		t.Run(fmt.Sprint(brokenOutbox), func(t *testing.T) {
			e, p, _ := connected(t)
			saveTestWebhook(t, e, p, "https://example.com/hook")
			if brokenOutbox {
				e.notificationEnqueueFault = func() error { return errors.New("optional outbox failure") }
			}
			e.Options.GoogleHTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return reply(r, 400, `{"error":"invalid_grant","error_description":"private provider details"}`), nil
			})}
			if _, err := e.ForceGoogleAccessToken(context.Background()); !isNeedsLogin(err) {
				t.Fatal("invalid grant was not surfaced", err)
			}
			if _, err := e.ForceGoogleAccessToken(context.Background()); !isNeedsLogin(err) {
				t.Fatal(err)
			}
			account, err := e.State.Get(context.Background(), "account", "google")
			if err != nil || account.State != "needs_login" {
				t.Fatal("outbox vetoed Google state", account.State, err)
			}
			rows, err := e.State.Scan(context.Background(), store.Query{Kind: notificationKind, Limit: 10})
			want := 1
			if brokenOutbox {
				want = 0
			}
			if err != nil || rows.Total != want {
				t.Fatal("Google transition repeated or missing", rows.Total, want, err)
			}
			if !brokenOutbox {
				var delivered notificationEvent
				e.notificationHTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					body, _ := io.ReadAll(r.Body)
					if strings.Contains(string(body), "private provider details") || strings.Contains(string(body), testRefresh) {
						t.Error("Google details leaked")
					}
					_ = json.Unmarshal(body, &delivered)
					return reply(r, 200, `{}`), nil
				})}
				e.deliverNotifications(context.Background(), time.Now())
				if delivered.Kind != "sign_in_required" || delivered.AccountID != "google" {
					t.Fatal(delivered)
				}
			}
		})
	}
}
