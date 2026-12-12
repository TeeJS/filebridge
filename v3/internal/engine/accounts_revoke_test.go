package engine

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

const (
	testRefresh = "refresh-PrivateMarker-4Hq"
	testAccess  = "access-PrivateMarker-8Lk"
)

// fakeGoogle stands in for Google's token, Drive identity and revoke endpoints.
type fakeGoogle struct {
	mu       sync.Mutex
	order    []string      // "token" and "revoke", in the order they arrived
	revoked  []string      // token values sent to the revoke endpoint
	problems []string      // anything wrong with a revoke request
	deadline time.Duration // time the revoke request was allowed
	onRevoke func(*http.Request) (*http.Response, error)
	refresh  string
}

func reply(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}
func (g *fakeGoogle) RoundTrip(req *http.Request) (*http.Response, error) {
	switch {
	case req.URL.Host == "www.googleapis.com":
		return reply(req, 200, `{"user":{"permissionId":"member-one","emailAddress":"member@example.test"}}`), nil
	case req.URL.String() == "https://oauth2.googleapis.com/token":
		g.mu.Lock()
		g.order = append(g.order, "token")
		refresh := g.refresh
		g.mu.Unlock()
		return reply(req, 200, `{"access_token":"`+testAccess+`","refresh_token":"`+refresh+`","token_type":"Bearer","expires_in":3600}`), nil
	case req.URL.String() == googleRevokeURL:
		body, _ := io.ReadAll(req.Body)
		form, _ := url.ParseQuery(string(body))
		g.mu.Lock()
		g.order = append(g.order, "revoke")
		g.revoked = append(g.revoked, form.Get("token"))
		if req.Method != "POST" {
			g.problems = append(g.problems, "method "+req.Method)
		}
		if req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			g.problems = append(g.problems, "content type "+req.Header.Get("Content-Type"))
		}
		if len(form) != 1 {
			g.problems = append(g.problems, "extra form fields")
		}
		if req.Header.Get("Authorization") != "" || req.URL.RawQuery != "" {
			g.problems = append(g.problems, "token placed outside the body")
		}
		if limit, ok := req.Context().Deadline(); ok {
			g.deadline = time.Until(limit)
		}
		handler := g.onRevoke
		g.mu.Unlock()
		if handler != nil {
			return handler(req)
		}
		return reply(req, 200, `{}`), nil
	}
	g.mu.Lock()
	g.problems = append(g.problems, "unexpected request to "+req.URL.Host+req.URL.Path)
	g.mu.Unlock()
	return reply(req, 404, `{}`), nil
}
func (g *fakeGoogle) seen() (order, revoked, problems []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string{}, g.order...), append([]string{}, g.revoked...), append([]string{}, g.problems...)
}

var revokeClient = GoogleConfigInput{ClientID: "pilot.apps.googleusercontent.com", ClientSecret: "private-client-secret", RedirectURL: "https://filebridge.example/api/v1/oauth/google/callback"}

func signIn(t *testing.T, e *Engine, p auth.Principal) {
	t.Helper()
	ctx := context.Background()
	started, err := e.ConnectGoogle(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(started.URL)
	if err = e.CompleteGoogle(ctx, u.Query().Get("state"), "one-time-code", started.BrowserBinding); err != nil {
		t.Fatal(err)
	}
}

// connected returns an engine with Google Drive signed in against the fake.
func connected(t *testing.T) (*Engine, auth.Principal, *fakeGoogle) {
	t.Helper()
	e, p := testEngine(t)
	google := &fakeGoogle{refresh: testRefresh}
	e.Options.GoogleHTTP = &http.Client{Transport: google}
	if _, err := e.SaveGoogleConfig(context.Background(), p, revokeClient); err != nil {
		t.Fatal(err)
	}
	signIn(t, e, p)
	return e, p, google
}

// stored reads the saved Google account record directly.
func stored(t *testing.T, e *Engine) googleAccount {
	t.Helper()
	r, err := e.State.Get(context.Background(), "account", "google")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.Decode[googleAccount](r)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

// gone asserts the account is disconnected locally with no token left to use.
func gone(t *testing.T, e *Engine) {
	t.Helper()
	saved := stored(t, e)
	if saved.View.State != "disconnected" || saved.Token != nil || saved.ClientID != "" || saved.IdentityID != "" {
		t.Fatalf("Google account was not removed locally: state %q, token kept %v", saved.View.State, saved.Token != nil)
	}
	if _, err := e.GoogleAccessToken(context.Background()); err == nil {
		t.Fatal("a disconnected account still produced an access token")
	}
	if _, err := e.ForceGoogleAccessToken(context.Background()); err == nil {
		t.Fatal("a disconnected account could still refresh")
	}
}

// unconfirmed asserts the fixed warning, and that nothing private is in it.
func unconfirmed(t *testing.T, err error, private ...string) {
	t.Helper()
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "unavailable" {
		t.Fatalf("want an unavailable warning, got %v", err)
	}
	if !strings.Contains(failure.Message, "did not confirm") || !strings.Contains(failure.Message, googleRevokeAdvice) {
		t.Fatalf("warning does not say what happened and what to do: %q", failure.Message)
	}
	for _, text := range append(private, testRefresh, testAccess, "private-client-secret") {
		if strings.Contains(err.Error(), text) || strings.Contains(failure.Message, text) {
			t.Fatalf("warning exposed %q: %q", text, failure.Message)
		}
	}
	if len(failure.Fields) != 0 {
		t.Fatalf("warning carried fields: %v", failure.Fields)
	}
}

func TestDisconnectRevokesTheRefreshTokenAfterLocalRemoval(t *testing.T) {
	e, p, google := connected(t)
	var during googleAccount
	google.onRevoke = func(req *http.Request) (*http.Response, error) {
		// Google is told only after the local record is already gone.
		during = stored(t, e)
		return reply(req, 200, `{}`), nil
	}
	if err := e.DisconnectGoogle(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	order, revoked, problems := google.seen()
	if len(problems) != 0 {
		t.Fatalf("bad revoke request: %v", problems)
	}
	if len(revoked) != 1 || revoked[0] != testRefresh {
		t.Fatalf("want one revocation of the refresh token, got %d", len(revoked))
	}
	if strings.Join(order, ",") != "token,revoke" {
		t.Fatalf("unexpected Google calls: %v", order)
	}
	if during.View.State != "disconnected" || during.Token != nil {
		t.Fatal("Google was contacted before the local removal was committed")
	}
	if google.deadline <= 0 || google.deadline > 11*time.Second {
		t.Fatalf("revocation is not bounded: %v", google.deadline)
	}
	gone(t, e)
	// A second disconnect has nothing left to withdraw.
	if err := e.DisconnectGoogle(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if _, revoked, _ = google.seen(); len(revoked) != 1 {
		t.Fatal("an already disconnected account was revoked again")
	}
}

func TestDisconnectWithNoAccountContactsNobody(t *testing.T) {
	e, p := testEngine(t)
	google := &fakeGoogle{}
	e.Options.GoogleHTTP = &http.Client{Transport: google}
	if err := e.DisconnectGoogle(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SaveGoogleConfig(context.Background(), p, revokeClient); err != nil {
		t.Fatal(err)
	}
	if err := e.DisconnectGoogle(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if order, _, _ := google.seen(); len(order) != 0 {
		t.Fatalf("Google was contacted with nothing to withdraw: %v", order)
	}
}

func TestFailedRevocationWarnsAndNeverRestoresTheToken(t *testing.T) {
	const body = "upstream-body-PrivateMarker"
	failures := map[string]func(*http.Request) (*http.Response, error){
		"network error": func(req *http.Request) (*http.Response, error) {
			return nil, errors.New("dial failed for token=" + testRefresh)
		},
		"server error": func(req *http.Request) (*http.Response, error) {
			return reply(req, 503, `{"error":"`+body+`"}`), nil
		},
		"refused for another reason": func(req *http.Request) (*http.Response, error) {
			return reply(req, 400, `{"error":"invalid_request","error_description":"`+body+`"}`), nil
		},
		"unreadable refusal": func(req *http.Request) (*http.Response, error) {
			return reply(req, 400, body), nil
		},
		"redirect": func(req *http.Request) (*http.Response, error) {
			return reply(req, 302, ``), nil
		},
	}
	for name, handler := range failures {
		t.Run(name, func(t *testing.T) {
			e, p, google := connected(t)
			google.onRevoke = handler
			unconfirmed(t, e.DisconnectGoogle(context.Background(), p), body)
			gone(t, e)
			accounts, err := e.Accounts(context.Background(), p)
			if err != nil || len(accounts) != 1 || accounts[0].State != "disconnected" || accounts[0].Message != "" {
				t.Fatalf("account view after a failed revocation: %+v %v", accounts, err)
			}
			// Trying again does not bring the token back or send it a second time.
			if err = e.DisconnectGoogle(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			if _, revoked, _ := google.seen(); len(revoked) != 1 {
				t.Fatalf("token was sent %d times", len(revoked))
			}
			gone(t, e)
		})
	}
}

func TestAlreadyInvalidTokenCountsAsWithdrawn(t *testing.T) {
	e, p, google := connected(t)
	google.onRevoke = func(req *http.Request) (*http.Response, error) {
		return reply(req, 400, `{"error":"invalid_token","error_description":"Token expired or revoked"}`), nil
	}
	if err := e.DisconnectGoogle(context.Background(), p); err != nil {
		t.Fatalf("a token Google already rejects should not warn: %v", err)
	}
	gone(t, e)
}

func TestAccessTokenIsRevokedWhenNoRefreshTokenIsStored(t *testing.T) {
	e, p, google := connected(t)
	saved := stored(t, e)
	saved.Token.RefreshToken = ""
	ctx := context.Background()
	r, _ := e.State.Get(ctx, "account", "google")
	next, _ := store.Encode("account", "google", saved)
	next.State = r.State
	if err := e.State.Update(ctx, func(tx *store.Tx) error { _, err := tx.Put(ctx, next, r.Version); return err }); err != nil {
		t.Fatal(err)
	}
	if err := e.DisconnectGoogle(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, revoked, _ := google.seen(); len(revoked) != 1 || revoked[0] != testAccess {
		t.Fatal("the stored access token was not withdrawn")
	}
}

func TestReplacingTheClientRevokesTheOldAccount(t *testing.T) {
	e, p, google := connected(t)
	ctx := context.Background()
	// Saving the same client again changes nothing and withdraws nothing.
	if _, err := e.SaveGoogleConfig(ctx, p, revokeClient); err != nil {
		t.Fatal(err)
	}
	if _, revoked, _ := google.seen(); len(revoked) != 0 {
		t.Fatal("saving the same client revoked the account")
	}
	if stored(t, e).View.State != "connected" {
		t.Fatal("saving the same client disconnected the account")
	}
	replacement := revokeClient
	replacement.ClientID = "different.apps.googleusercontent.com"
	replacement.ClientSecret = "second-private-secret"
	config, err := e.SaveGoogleConfig(ctx, p, replacement)
	if err != nil || config.ClientID != replacement.ClientID {
		t.Fatalf("replace client: %+v %v", config, err)
	}
	_, revoked, problems := google.seen()
	if len(problems) != 0 || len(revoked) != 1 || revoked[0] != testRefresh {
		t.Fatalf("old account was not withdrawn once: %d revocations, %v", len(revoked), problems)
	}
	gone(t, e)
}

func TestReplacingTheClientStillSavesWhenRevocationFails(t *testing.T) {
	e, p, google := connected(t)
	ctx := context.Background()
	google.onRevoke = func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("unreachable " + testRefresh)
	}
	replacement := revokeClient
	replacement.ClientID = "different.apps.googleusercontent.com"
	replacement.ClientSecret = "second-private-secret"
	_, err := e.SaveGoogleConfig(ctx, p, replacement)
	unconfirmed(t, err, "second-private-secret")
	if !strings.Contains(err.Error(), "was saved") {
		t.Fatalf("warning does not say the new client was saved: %q", err.Error())
	}
	settings, err := e.googleSettings(ctx)
	if err != nil || settings.ClientID != replacement.ClientID || settings.ClientSecret != replacement.ClientSecret {
		t.Fatal("the new client was not kept after a failed revocation")
	}
	gone(t, e)
	// The new client works for a fresh sign-in, and that sign-in is not withdrawn.
	google.onRevoke = nil
	signIn(t, e, p)
	if _, revoked, _ := google.seen(); len(revoked) != 1 {
		t.Fatal("the new sign-in was revoked")
	}
	if stored(t, e).View.State != "connected" {
		t.Fatal("could not sign in with the new client")
	}
}

func TestOpenSignInRequestsDieWithTheDisconnect(t *testing.T) {
	e, p, google := connected(t)
	ctx := context.Background()
	started, err := e.ConnectGoogle(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.DisconnectGoogle(ctx, p); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(started.URL)
	if err = e.CompleteGoogle(ctx, u.Query().Get("state"), "one-time-code", started.BrowserBinding); err == nil {
		t.Fatal("a sign-in opened before the disconnect was completed after it")
	}
	if order, _, _ := google.seen(); strings.Join(order, ",") != "token,revoke" {
		t.Fatalf("the dead sign-in still reached Google: %v", order)
	}
	gone(t, e)
}

func TestNewSignInWaitsForTheWithdrawalAndSurvivesIt(t *testing.T) {
	const second = "refresh-SecondMarker-2Vn"
	e, p, google := connected(t)
	ctx := context.Background()
	arrived, release := make(chan struct{}), make(chan struct{})
	google.onRevoke = func(req *http.Request) (*http.Response, error) {
		close(arrived)
		<-release
		return reply(req, 200, `{}`), nil
	}
	disconnected := make(chan error, 1)
	go func() { disconnected <- e.DisconnectGoogle(ctx, p) }()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the withdrawal was never sent")
	}
	// The old account is already gone, and a new sign-in is started while Google is
	// still being told about the old one.
	google.mu.Lock()
	google.refresh = second
	google.mu.Unlock()
	started, err := e.ConnectGoogle(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(started.URL)
	signedIn := make(chan error, 1)
	go func() {
		signedIn <- e.CompleteGoogle(ctx, u.Query().Get("state"), "one-time-code", started.BrowserBinding)
	}()
	select {
	case err = <-signedIn:
		t.Fatalf("a new sign-in completed while the old withdrawal was in flight: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if order, _, _ := google.seen(); strings.Join(order, ",") != "token,revoke" {
		t.Fatalf("the new sign-in was exchanged before the withdrawal finished: %v", order)
	}
	close(release)
	if err = <-disconnected; err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-signedIn:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the new sign-in never completed")
	}
	order, revoked, problems := google.seen()
	if len(problems) != 0 || strings.Join(order, ",") != "token,revoke,token" {
		t.Fatalf("unexpected Google calls: %v %v", order, problems)
	}
	if len(revoked) != 1 || revoked[0] != testRefresh {
		t.Fatal("something other than the old token was withdrawn")
	}
	saved := stored(t, e)
	if saved.View.State != "connected" || saved.Token == nil || saved.Token.RefreshToken != second {
		t.Fatal("the new sign-in did not survive the old withdrawal")
	}
}

func TestWithdrawalIsSentEvenIfTheRequestIsAbandoned(t *testing.T) {
	e, p, google := connected(t)
	ctx, cancel := context.WithCancel(context.Background())
	var cancelled error
	google.onRevoke = func(req *http.Request) (*http.Response, error) {
		// The caller goes away just as Google is contacted.
		cancel()
		cancelled = req.Context().Err()
		return reply(req, 200, `{}`), nil
	}
	if err := e.DisconnectGoogle(ctx, p); err != nil {
		t.Fatal(err)
	}
	if cancelled != nil {
		t.Fatalf("the withdrawal was tied to the caller's request: %v", cancelled)
	}
	gone(t, e)
}
