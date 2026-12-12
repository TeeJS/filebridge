package browserworker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testToken = "worker-token-0123456789abcdef0123456789"
	testTask  = "0123456789abcdef0123456789abcdef"
	testLogin = "fedcba9876543210fedcba9876543210"
)

func newTestClient(t *testing.T, handler http.Handler, change func(*Options)) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	options := Options{BaseURL: server.URL, Token: testToken}
	if change != nil {
		change(&options)
	}
	client, err := New(options)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// shared is handler state that a test changes between requests.
type shared[T any] struct {
	mu    sync.Mutex
	value T
}

func hold[T any](value T) *shared[T] { return &shared[T]{value: value} }

func (s *shared[T]) get() T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value
}

func (s *shared[T]) set(value T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.value = value
}

func reply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func wantKind(t *testing.T, err error, kind string) *Error {
	t.Helper()
	var got *Error
	if !errors.As(err, &got) {
		t.Fatalf("want a %s error, got %v", kind, err)
	}
	if got.Kind != kind {
		t.Fatalf("want kind %s, got %s: %s", kind, got.Kind, got.Message)
	}
	return got
}

func TestNewRejectsUnsafeConfiguration(t *testing.T) {
	addresses := []string{
		"", "worker:17332", "ftp://worker:17332", "http://", "http://worker:17332/v1", "http://worker:17332?x=1",
		"http://worker:17332/#x", "http://user:pass@worker:17332", "http://user@worker:17332",
	}
	for _, address := range addresses {
		if _, err := New(Options{BaseURL: address, Token: testToken}); KindOf(err) != KindConfig {
			t.Errorf("address %q: want a config error, got %v", address, err)
		}
	}
	tokens := []string{"", "short", strings.Repeat("a", 31), strings.Repeat("a", 513), strings.Repeat("a", 32) + " ", strings.Repeat("a", 20) + " " + strings.Repeat("a", 20), strings.Repeat("a", 32) + "\n", strings.Repeat("é", 40)}
	for _, token := range tokens {
		if _, err := New(Options{BaseURL: "http://worker:17332", Token: token}); KindOf(err) != KindConfig {
			t.Errorf("token of %d bytes: want a config error, got %v", len(token), err)
		}
	}
	if _, err := New(Options{BaseURL: "http://worker:17332", Token: testToken, SpoolDir: t.TempDir() + "/missing"}); KindOf(err) != KindConfig {
		t.Errorf("missing spool: want a config error, got %v", err)
	}
	for _, address := range []string{"http://worker:17332", "http://worker:17332/", "https://worker.internal", "http://127.0.0.1:17332", "http://[::1]:17332"} {
		client, err := New(Options{BaseURL: address, Token: testToken})
		if err != nil {
			t.Errorf("address %q: %v", address, err)
			continue
		}
		_ = client.Close()
	}
}

func TestHealthSendsBearerAndChecksProtocol(t *testing.T) {
	protocol := hold("1")
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/health" || r.Header.Get("Authorization") != "Bearer "+testToken {
			reply(w, 401, `{"error":{"code":"unauthorized","message":"no"}}`)
			return
		}
		reply(w, 200, `{"status":"ok","protocol":`+protocol.get()+`,"browserAvailable":true,"interactiveAvailable":false,"future":"ignored"}`)
	}), nil)
	health, err := client.Health(context.Background())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if !health.BrowserAvailable || health.InteractiveAvailable || health.Protocol != 1 {
		t.Fatalf("unexpected health: %+v", health)
	}
	protocol.set("2")
	_, err = client.Health(context.Background())
	wantKind(t, err, KindProtocol)
}

func TestWorkerErrorsAreMappedAndSanitized(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		reply(w, 200, `{"status":"ok","protocol":1}`)
	}))
	defer other.Close()

	cases := []struct {
		name     string
		status   int
		body     string
		location string
		kind     string
		code     string
	}{
		{"unauthorized", 401, `{"error":{"code":"unauthorized","message":"A valid worker token is required."}}`, "", KindUnauthorized, "unauthorized"},
		{"forbidden", 403, `{}`, "", KindUnauthorized, ""},
		{"validation", 400, `{"error":{"code":"validation","message":"The task is not valid.","issues":[{"path":"rule.hosts","message":"Add a host."}]}}`, "", KindValidation, "validation"},
		{"not found", 404, `{"error":{"code":"not_found","message":"Not found."}}`, "", KindNotFound, "not_found"},
		{"task running", 409, `{"error":{"code":"task_running","message":"This task is already running."}}`, "", KindBusy, "task_running"},
		{"profile busy", 409, `{"error":{"code":"profile-busy","message":"busy"}}`, "", KindBusy, "profile-busy"},
		{"display busy", 409, `{"error":{"code":"display-busy","message":"busy"}}`, "", KindBusy, "display-busy"},
		{"too large", 413, `{"error":{"code":"too_large","message":"big"}}`, "", KindRequest, "too_large"},
		{"spool full", 507, `{"error":{"code":"spool_full","message":"The download spool is full."}}`, "", KindSpoolFull, "spool_full"},
		{"interactive unavailable", 503, `{"error":{"code":"interactive-unavailable","message":"no display"}}`, "", KindUnavailable, "interactive-unavailable"},
		{"internal", 500, `{"error":{"code":"internal","message":"The worker hit an unexpected error."}}`, "", KindWorker, "internal"},
		{"not json", 502, `<html>bad gateway</html>`, "", KindWorker, ""},
		{"bad code is dropped", 500, `{"error":{"code":"Bad Code!","message":"x"}}`, "", KindWorker, ""},
		{"redirect is not followed", 302, ``, other.URL + "/v1/health", KindProtocol, ""},
		{"odd status", 418, `{}`, "", KindProtocol, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.location != "" {
					w.Header().Set("Location", tc.location)
				}
				reply(w, tc.status, tc.body)
			}), nil)
			_, err := client.Health(context.Background())
			got := wantKind(t, err, tc.kind)
			if got.Status != tc.status || got.Code != tc.code {
				t.Fatalf("want status %d code %q, got %d %q", tc.status, tc.code, got.Status, got.Code)
			}
			if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "127.0.0.1") {
				t.Fatalf("error text exposes the token or address: %q", err.Error())
			}
			if tc.name == "validation" && (len(got.Issues) != 1 || got.Issues[0].Path != "rule.hosts") {
				t.Fatalf("issues not carried: %+v", got.Issues)
			}
		})
	}
	if elsewhere.Load() != 0 {
		t.Fatalf("a redirect was followed %d time(s); the bearer left the worker", elsewhere.Load())
	}
}

func TestWorkerMessageIsOnlyKeptAsCleanedDetail(t *testing.T) {
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 500, `{"error":{"code":"internal","message":"bad\u001b[31m\nthing‮"}}`)
	}), nil)
	_, err := client.Health(context.Background())
	got := wantKind(t, err, KindWorker)
	if got.Detail != "bad[31m thing" {
		t.Fatalf("detail not cleaned: %q", got.Detail)
	}
	if strings.Contains(got.Message, "thing") {
		t.Fatalf("worker text leaked into the message: %q", got.Message)
	}
}

func TestUnreachableWorkerHidesItsAddress(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	address := server.URL
	server.Close()
	client, err := New(Options{BaseURL: address, Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, err = client.Health(context.Background())
	wantKind(t, err, KindUnreachable)
	if strings.Contains(err.Error(), strings.TrimPrefix(address, "http://")) || errors.Unwrap(err) != nil {
		t.Fatalf("error exposes the address or its cause: %q", err.Error())
	}
}

func TestCallsHonourDeadlineAndCancellation(t *testing.T) {
	release := make(chan struct{})
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}), nil)
	t.Cleanup(func() { close(release) })

	deadline, cancelDeadline := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelDeadline()
	_, err := client.Health(deadline)
	wantKind(t, err, KindTimeout)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a timeout must unwrap to context.DeadlineExceeded: %v", err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err = client.Health(cancelled)
	wantKind(t, err, KindCancelled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancellation must unwrap to context.Canceled: %v", err)
	}
}

func TestOversizedOrUnreadableAnswersAreRefused(t *testing.T) {
	// Each answer is content type, then body.
	answer := hold([2]string{"application/json", `{"status":"ok","protocol":1,"pad":"` + strings.Repeat("x", 2<<20) + `"}`})
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := answer.get()
		w.Header().Set("Content-Type", current[0])
		_, _ = w.Write([]byte(current[1]))
	}), nil)
	_, err := client.Health(context.Background())
	wantKind(t, err, KindProtocol)

	answer.set([2]string{"application/json", `{"status":"ok"`})
	_, err = client.Health(context.Background())
	wantKind(t, err, KindProtocol)

	answer.set([2]string{"text/html", `{"status":"ok","protocol":1}`})
	_, err = client.Health(context.Background())
	wantKind(t, err, KindProtocol)
}

func TestValidateRule(t *testing.T) {
	answer := hold(`{"valid":false,"issues":[{"path":"hosts","message":"Add\u0007 a host."}]}`)
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/rules/validate" {
			http.NotFound(w, r)
			return
		}
		reply(w, 200, answer.get())
	}), nil)
	result, err := client.ValidateRule(context.Background(), map[string]any{"protocol": 1})
	if err != nil {
		t.Fatalf("ValidateRule: %v", err)
	}
	if result.Valid || len(result.Issues) != 1 || result.Issues[0].Message != "Add a host." {
		t.Fatalf("unexpected result: %+v", result)
	}
	answer.set(`{"valid":true,"issues":[{"path":"hosts","message":"x"}]}`)
	_, err = client.ValidateRule(context.Background(), map[string]any{})
	wantKind(t, err, KindProtocol)
	answer.set(`{"valid":true,"issues":[]}`)
	result, err = client.ValidateRule(context.Background(), map[string]any{})
	if err != nil || !result.Valid {
		t.Fatalf("valid rule: %+v %v", result, err)
	}
}

func TestLoginSessionCalls(t *testing.T) {
	var requests atomic.Int32
	start := hold(`{"id":"` + testLogin + `","path":"/v1/interactive/` + testLogin + `/","expiresAt":"2026-12-12T10:10:00.000Z"}`)
	status := hold(`{"state":"waiting","message":"Still\tstarting."}`)
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/login-sessions":
			reply(w, 200, start.get())
		case "GET /v1/login-sessions/" + testLogin + "/status", "POST /v1/login-sessions/" + testLogin + "/complete":
			reply(w, 200, status.get())
		case "DELETE /v1/login-sessions/" + testLogin:
			reply(w, 200, `{"ok":true}`)
		default:
			reply(w, 404, `{"error":{"code":"not_found","message":"Not found."}}`)
		}
	}), nil)
	ctx := context.Background()

	session, err := client.StartLogin(ctx, LoginRequest{Profile: "mystery-makers", StartURL: "https://example.com/"})
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	if session.ID != testLogin || session.Path != "/v1/interactive/"+testLogin+"/" || session.ExpiresAt.Year() != 2026 {
		t.Fatalf("unexpected session: %+v", session)
	}
	got, err := client.LoginStatus(ctx, testLogin)
	if err != nil || got.State != LoginWaiting || got.Message != "Still starting." {
		t.Fatalf("LoginStatus: %+v %v", got, err)
	}
	status.set(`{"state":"connected"}`)
	got, err = client.CompleteLogin(ctx, testLogin)
	if err != nil || got.State != LoginConnected {
		t.Fatalf("CompleteLogin: %+v %v", got, err)
	}
	if err = client.AbandonLogin(ctx, testLogin); err != nil {
		t.Fatalf("AbandonLogin: %v", err)
	}

	status.set(`{"state":"signed-in-probably"}`)
	_, err = client.LoginStatus(ctx, testLogin)
	wantKind(t, err, KindProtocol)

	// A session whose viewer path points anywhere else is refused.
	for _, bad := range []string{
		`{"id":"` + testLogin + `","path":"/v1/interactive/` + testTask + `/","expiresAt":"2026-12-12T10:10:00.000Z"}`,
		`{"id":"` + testLogin + `","path":"https://evil.example/","expiresAt":"2026-12-12T10:10:00.000Z"}`,
		`{"id":"../x","path":"/v1/interactive/../x/","expiresAt":"2026-12-12T10:10:00.000Z"}`,
		`{"id":"` + testLogin + `","path":"/v1/interactive/` + testLogin + `/"}`,
	} {
		start.set(bad)
		_, err = client.StartLogin(ctx, LoginRequest{Profile: "mystery-makers"})
		wantKind(t, err, KindProtocol)
	}

	// Malformed ids never reach the worker.
	before := requests.Load()
	_, err = client.LoginStatus(ctx, "../tasks/"+testTask)
	wantKind(t, err, KindRequest)
	_, err = client.CompleteLogin(ctx, "")
	wantKind(t, err, KindRequest)
	wantKind(t, client.AbandonLogin(ctx, "ABC"), KindRequest)
	_, err = client.StartLogin(ctx, LoginRequest{Profile: "Not Valid"})
	wantKind(t, err, KindRequest)
	if requests.Load() != before {
		t.Fatalf("a malformed id was sent to the worker")
	}
}

func TestDeleteTask(t *testing.T) {
	type canned struct {
		status int
		body   string
	}
	answer := hold(canned{200, `{"ok":true}`})
	last := hold("")
	var requests atomic.Int32
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		last.set(r.Method + " " + r.URL.Path)
		current := answer.get()
		reply(w, current.status, current.body)
	}), nil)
	ctx := context.Background()
	if err := client.DeleteTask(ctx, testTask); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if last.get() != "DELETE /v1/tasks/"+testTask {
		t.Fatalf("unexpected request: %s", last.get())
	}
	answer.set(canned{200, `{"ok":false}`})
	wantKind(t, client.DeleteTask(ctx, testTask), KindProtocol)
	// The worker refuses to delete a folder that holds files it does not own.
	answer.set(canned{500, `{"error":{"code":"internal","message":"The worker hit an unexpected error."}}`})
	wantKind(t, client.DeleteTask(ctx, testTask), KindWorker)
	wantKind(t, client.DeleteTask(ctx, "../"+testTask), KindRequest)
	wantKind(t, client.DeleteTask(ctx, strings.ToUpper(testTask)), KindRequest)
	if requests.Load() != 3 {
		t.Fatalf("a malformed task id was sent to the worker (%d requests)", requests.Load())
	}
}

func TestCleanText(t *testing.T) {
	cases := map[string]string{
		"":                           "",
		"  plain  ":                  "plain",
		"line\none\ttwo":             "line one two",
		"esc\x1b[0m":                 "esc[0m",
		"rtl‮evil​":        "rtlevil",
		"bad\xffutf8":                "badutf8",
		strings.Repeat("é", 400):     strings.Repeat("é", 300),
		"sep arator there": "sep arator there",
	}
	for input, want := range cases {
		if got := cleanText(input, 300); got != want {
			t.Errorf("cleanText(%q) = %q, want %q", input, got, want)
		}
	}
	for value, want := range map[string]bool{"/posts/alpha": true, "/a‮b": false, " /a": false, "/a\nb": false, "/a\xff": false} {
		if isCleanText(value) != want {
			t.Errorf("isCleanText(%q) = %v, want %v", value, !want, want)
		}
	}
}
