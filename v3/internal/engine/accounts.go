package engine

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/netguard"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"golang.org/x/oauth2"
)

type googleSettings struct{ ClientID, ClientSecret, RedirectURL string }
type googleAccount struct {
	View       model.Account
	Token      *oauth2.Token
	ClientID   string
	IdentityID string
}
type oauthState struct {
	Principal             auth.Principal
	Verifier              string
	BindingHash           string
	ExpiresAt             time.Time
	Used                  bool
	ClientID, RedirectURL string
}
type GoogleConfigInput struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	RedirectURL  string `json:"redirectUrl"`
}
type ConnectResult struct {
	URL            string    `json:"url"`
	ExpiresAt      time.Time `json:"expiresAt"`
	BrowserBinding string    `json:"-"`
}

func (e *Engine) googleSettings(ctx context.Context) (googleSettings, error) {
	r, err := e.State.Get(ctx, "google_config", "main")
	if errors.Is(err, store.ErrNotFound) {
		return googleSettings{}, nil
	}
	if err != nil {
		return googleSettings{}, err
	}
	return store.Decode[googleSettings](r)
}
func (e *Engine) googleConfig(ctx context.Context) (model.GoogleConfig, error) {
	v, err := e.googleSettings(ctx)
	return model.GoogleConfig{ClientID: v.ClientID, ClientSecretSet: v.ClientSecret != "", RedirectURL: v.RedirectURL}, err
}
func (e *Engine) SaveGoogleConfig(ctx context.Context, p auth.Principal, input GoogleConfigInput) (model.GoogleConfig, error) {
	if err := e.admin(ctx, p); err != nil {
		return model.GoogleConfig{}, err
	}
	input.ClientID = strings.TrimSpace(input.ClientID)
	input.RedirectURL = strings.TrimSpace(input.RedirectURL)
	fields := map[string]string{}
	if input.ClientID == "" || len(input.ClientID) > 500 || !strings.HasSuffix(input.ClientID, ".apps.googleusercontent.com") {
		fields["clientId"] = "Use the client ID from a Google web application OAuth client."
	}
	callback, err := url.Parse(input.RedirectURL)
	if err != nil || callback.Scheme != "https" || callback.User != nil || callback.Host == "" || callback.RawQuery != "" || callback.Fragment != "" || callback.Path != "/api/v1/oauth/google/callback" {
		fields["redirectUrl"] = "Use the registered HTTPS callback ending in /api/v1/oauth/google/callback."
	}
	if e.Options.PublicURL != "" && input.RedirectURL != strings.TrimRight(e.Options.PublicURL, "/")+"/api/v1/oauth/google/callback" {
		fields["redirectUrl"] = "The callback must match this installation's configured public URL."
	}
	if len(input.ClientSecret) > 4096 {
		fields["clientSecret"] = "The client secret is too long."
	}
	if len(fields) > 0 {
		return model.GoogleConfig{}, validation(fields)
	}
	e.oauthMu.Lock()
	defer e.oauthMu.Unlock()
	withdrawn := ""
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		withdrawn = ""
		old, err := tx.Get(ctx, "google_config", "main")
		var previous googleSettings
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil {
			previous, err = store.Decode[googleSettings](old)
			if err != nil {
				return err
			}
		}
		secret := input.ClientSecret
		if secret == "" && previous.ClientID == input.ClientID {
			secret = previous.ClientSecret
		}
		if secret == "" {
			return validation(map[string]string{"clientSecret": "Enter the client secret for this client ID."})
		}
		next, err := store.Encode("google_config", "main", googleSettings{ClientID: input.ClientID, ClientSecret: secret, RedirectURL: input.RedirectURL})
		if err != nil {
			return err
		}
		if _, err = tx.Put(ctx, next, old.Version); err != nil {
			return err
		}
		if previous.ClientID != "" && previous.ClientID != input.ClientID {
			withdrawn, err = disconnectGoogleTx(ctx, tx)
			return err
		}
		return nil
	})
	if err != nil {
		return model.GoogleConfig{}, err
	}
	e.Events.Publish(events.Change{Kind: "account", ID: "google"})
	// The new client is saved and the old account is gone locally. oauthMu is still
	// held, so no new sign-in can complete until Google has been told.
	if !e.revokeGoogle(ctx, withdrawn) {
		return model.GoogleConfig{}, fail("unavailable", "The new Google client was saved and Google Drive was disconnected here, but Google did not confirm that the old access was withdrawn. "+googleRevokeAdvice)
	}
	return e.googleConfig(ctx)
}

const googleRevokeURL = "https://oauth2.googleapis.com/revoke"
const googleRevokeAdvice = "To be sure, remove FileBridge under Third-party access in your Google Account."

// revokeGoogle asks Google to withdraw a token that has already been deleted here.
// It is best effort and bounded: the caller has committed the local change first, and
// a failure never restores the token. It reports whether Google confirmed that the
// token no longer works. Neither the token nor Google's reply leaves this function.
func (e *Engine) revokeGoogle(ctx context.Context, token string) bool {
	if token == "" {
		return true
	}
	// The request that asked for this may be abandoned; the withdrawal should still be sent.
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(bounded, "POST", googleRevokeURL, strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		return false
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := e.googleHTTP().Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode == 200 {
		return true
	}
	// Google answers 400 invalid_token for a token that is already revoked or expired,
	// which is the outcome wanted.
	if response.StatusCode != 400 {
		return false
	}
	var reply struct {
		Error string `json:"error"`
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&reply); err != nil {
		return false
	}
	return reply.Error == "invalid_token"
}
func (e *Engine) googleHTTP() *http.Client {
	if e.Options.GoogleHTTP != nil {
		return e.Options.GoogleHTTP
	}
	return netguard.NewClient(netguard.Policy{Hosts: []string{"oauth2.googleapis.com", "www.googleapis.com"}})
}
func googleOAuth(v googleSettings) *oauth2.Config {
	return &oauth2.Config{ClientID: v.ClientID, ClientSecret: v.ClientSecret, RedirectURL: v.RedirectURL, Scopes: []string{"https://www.googleapis.com/auth/drive.readonly"}, Endpoint: oauth2.Endpoint{AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token", AuthStyle: oauth2.AuthStyleInParams}}
}
func (e *Engine) ConnectGoogle(ctx context.Context, p auth.Principal) (ConnectResult, error) {
	if err := e.admin(ctx, p); err != nil {
		return ConnectResult{}, err
	}
	v, err := e.googleSettings(ctx)
	if err != nil {
		return ConnectResult{}, err
	}
	if v.ClientID == "" || v.ClientSecret == "" {
		return ConnectResult{}, fail("validation", "Configure the Google OAuth client first.")
	}
	raw, err := auth.GenerateToken()
	if err != nil {
		return ConnectResult{}, err
	}
	binding, err := auth.GenerateToken()
	if err != nil {
		return ConnectResult{}, err
	}
	state := oauthState{Principal: p, Verifier: oauth2.GenerateVerifier(), BindingHash: auth.Hash(binding), ExpiresAt: time.Now().UTC().Add(10 * time.Minute), ClientID: v.ClientID, RedirectURL: v.RedirectURL}
	if err = e.saveOAuthState(ctx, raw, state); err != nil {
		return ConnectResult{}, err
	}
	return ConnectResult{URL: googleOAuth(v).AuthCodeURL(raw, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent"), oauth2.S256ChallengeOption(state.Verifier)), ExpiresAt: state.ExpiresAt, BrowserBinding: binding}, nil
}

// saveOAuthState keeps one open sign-in request and drops those that have ended.
func (e *Engine) saveOAuthState(ctx context.Context, raw string, state oauthState) error {
	r, err := store.Encode("oauth_state", auth.Hash(raw), state)
	if err != nil {
		return err
	}
	r.State = "pending"
	return e.State.Update(ctx, func(tx *store.Tx) error {
		rows, err := tx.Scan(ctx, store.Query{Kind: "oauth_state", Limit: 100000})
		if err != nil {
			return err
		}
		pending := 0
		for _, old := range rows.Items {
			value, err := store.Decode[oauthState](old)
			if err != nil {
				return err
			}
			if value.Used || !time.Now().Before(value.ExpiresAt) {
				if err = tx.Delete(ctx, old.Kind, old.ID, old.Version); err != nil {
					return err
				}
			} else {
				pending++
			}
		}
		if pending >= 8 {
			return fail("unavailable", "Too many sign-in requests are open. Finish one or wait ten minutes.")
		}
		_, err = tx.Put(ctx, r, 0)
		return err
	})
}
func (e *Engine) CompleteGoogle(ctx context.Context, rawState, code, binding string) error {
	if rawState == "" || len(rawState) > 200 || code == "" || len(code) > 8192 || binding == "" || len(binding) > 200 {
		return fail("validation", "The Google authorization callback is incomplete.")
	}
	e.oauthMu.Lock()
	defer e.oauthMu.Unlock()
	var state oauthState
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "oauth_state", auth.Hash(rawState))
		if err != nil {
			return fail("validation", "This sign-in request is invalid or expired.")
		}
		state, err = store.Decode[oauthState](r)
		if err != nil {
			return err
		}
		if state.Used || !time.Now().Before(state.ExpiresAt) {
			return fail("validation", "This sign-in request has expired or was already used.")
		}
		if subtle.ConstantTimeCompare([]byte(state.BindingHash), []byte(auth.Hash(binding))) != 1 {
			return fail("validation", "This callback belongs to another browser. Start sign-in again here.")
		}
		if _, err = e.Auth.RevalidateTx(ctx, tx, state.Principal); err != nil {
			return err
		}
		return tx.Delete(ctx, r.Kind, r.ID, r.Version)
	})
	if err != nil {
		return err
	}
	v, err := e.googleSettings(ctx)
	if err != nil {
		return err
	}
	if v.ClientID != state.ClientID || v.RedirectURL != state.RedirectURL {
		return fail("validation", "The OAuth client changed; start sign-in again.")
	}
	bounded, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	oauthCtx := context.WithValue(bounded, oauth2.HTTPClient, e.googleHTTP())
	token, err := googleOAuth(v).Exchange(oauthCtx, code, oauth2.VerifierOption(state.Verifier))
	if err != nil {
		return fail("needs_login", "Google could not complete sign-in. Start a new sign-in request.")
	}
	if token.RefreshToken == "" {
		return fail("needs_login", "Google did not issue an offline refresh token. Reconnect and grant offline access.")
	}
	if granted, ok := token.Extra("scope").(string); ok && !scopeIncludes(granted, "https://www.googleapis.com/auth/drive.readonly") {
		return fail("needs_login", "Google Drive read access was not granted. Reconnect and enable Drive access.")
	}
	identity, label, err := e.googleIdentity(bounded, token.AccessToken)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	account := googleAccount{View: model.Account{ID: "google", Provider: "drive", Label: label, State: "connected", LastCheckedAt: &now, LastRefreshAt: &now}, Token: token, ClientID: v.ClientID, IdentityID: identity}
	if err = e.State.Update(ctx, func(tx *store.Tx) error {
		if _, err := e.Auth.RevalidateTx(ctx, tx, state.Principal); err != nil {
			return err
		}
		old, err := tx.Get(ctx, "account", "google")
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil {
			previous, err := store.Decode[googleAccount](old)
			if err != nil {
				return err
			}
			if previous.IdentityID != "" && previous.IdentityID != identity && previous.View.State != "disconnected" {
				return fail("oauth_account_changed", "A different Google account was selected. Disconnect the existing Google account before switching accounts.")
			}
		}
		next, err := store.Encode("account", "google", account)
		if err != nil {
			return err
		}
		next.State = "connected"
		_, err = tx.Put(ctx, next, old.Version)
		return err
	}); err != nil {
		return err
	}
	e.Events.Publish(events.Change{Kind: "account", ID: "google"})
	return nil
}

// disconnectGoogleTx removes the stored Google tokens and every open sign-in request.
// It returns the token to withdraw at Google once the transaction has committed; the
// caller must not contact Google from inside the transaction.
func disconnectGoogleTx(ctx context.Context, tx *store.Tx) (string, error) {
	states, err := tx.Scan(ctx, store.Query{Kind: "oauth_state", Limit: 100000})
	if err != nil {
		return "", err
	}
	for _, r := range states.Items {
		if err = tx.Delete(ctx, r.Kind, r.ID, r.Version); err != nil {
			return "", err
		}
	}
	old, err := tx.Get(ctx, "account", "google")
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	previous, err := store.Decode[googleAccount](old)
	if err != nil {
		return "", err
	}
	next, err := store.Encode("account", "google", googleAccount{View: model.Account{ID: "google", Provider: "drive", Label: "Google Drive", State: "disconnected"}})
	if err != nil {
		return "", err
	}
	next.State = "disconnected"
	if _, err = tx.Put(ctx, next, old.Version); err != nil {
		return "", err
	}
	if previous.Token == nil {
		return "", nil
	}
	// Revoking the refresh token withdraws the whole grant; the access token is the
	// fallback for a record that never held one.
	if previous.Token.RefreshToken != "" {
		return previous.Token.RefreshToken, nil
	}
	return previous.Token.AccessToken, nil
}
func (e *Engine) DisconnectGoogle(ctx context.Context, p auth.Principal) error {
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	e.oauthMu.Lock()
	defer e.oauthMu.Unlock()
	withdrawn := ""
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		var err error
		withdrawn, err = disconnectGoogleTx(ctx, tx)
		return err
	})
	if err != nil {
		return err
	}
	e.Events.Publish(events.Change{Kind: "account", ID: "google"})
	// Local removal is committed. oauthMu is still held, so a sign-in started after this
	// point cannot be exchanged, and so cannot be caught by this withdrawal.
	if !e.revokeGoogle(ctx, withdrawn) {
		return fail("unavailable", "Google Drive was disconnected here, but Google did not confirm that access was withdrawn. "+googleRevokeAdvice)
	}
	return nil
}
func (e *Engine) Accounts(ctx context.Context, p auth.Principal) ([]model.Account, error) {
	if err := e.requireList(ctx, p, "accounts:read", ""); err != nil {
		return nil, err
	}
	allowed, err := e.permittedSources(ctx, p, "accounts:read")
	if err != nil {
		return nil, err
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "account", Limit: 10000})
	if err != nil {
		return nil, err
	}
	out := []model.Account{}
	hasGoogle := false
	for _, r := range rows.Items {
		if p.Role != "admin" && !allowed[r.ID] {
			continue
		}
		var view model.Account
		if r.ID == "google" {
			value, err := store.Decode[googleAccount](r)
			if err != nil {
				return nil, err
			}
			view = value.View
			hasGoogle = true
		} else {
			value, err := store.Decode[struct{ View model.Account }](r)
			if err != nil {
				return nil, err
			}
			view = value.View
		}
		out = append(out, view)
	}
	if !hasGoogle && (p.Role == "admin" || allowed["google"]) {
		out = append(out, model.Account{ID: "google", Provider: "drive", Label: "Google Drive", State: "disconnected"})
	}
	missing, err := e.missingServers(ctx, out, func(id string) bool { return p.Role == "admin" || allowed[id] })
	return append(out, missing...), err
}

// GoogleAccessToken serializes refresh and persists the latest refresh token before
// returning it. Provider errors never carry OAuth response bodies into the API.
func (e *Engine) GoogleAccessToken(ctx context.Context) (string, error) {
	return e.googleAccessToken(ctx, false)
}
func (e *Engine) ForceGoogleAccessToken(ctx context.Context) (string, error) {
	return e.googleAccessToken(ctx, true)
}
func (e *Engine) googleAccessToken(ctx context.Context, force bool) (string, error) {
	e.oauthMu.Lock()
	defer e.oauthMu.Unlock()
	r, err := e.State.Get(ctx, "account", "google")
	if err != nil {
		return "", fail("needs_login", "Connect Google Drive in Accounts.")
	}
	saved, err := store.Decode[googleAccount](r)
	if err != nil {
		return "", err
	}
	if saved.Token == nil || saved.View.State != "connected" {
		return "", fail("needs_login", "Reconnect Google Drive in Accounts.")
	}
	v, err := e.googleSettings(ctx)
	if err != nil {
		return "", err
	}
	if saved.ClientID != v.ClientID {
		return "", fail("needs_login", "The Google OAuth client changed; reconnect Google Drive.")
	}
	if saved.Token.Valid() && !force {
		return saved.Token.AccessToken, nil
	}
	if force {
		saved.Token.Expiry = time.Now().Add(-time.Minute)
	}
	bounded, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	token, refreshErr := googleOAuth(v).TokenSource(context.WithValue(bounded, oauth2.HTTPClient, e.googleHTTP()), saved.Token).Token()
	now := time.Now().UTC()
	saved.View.LastCheckedAt = &now
	if refreshErr != nil {
		var response *oauth2.RetrieveError
		if errors.As(refreshErr, &response) && (response.ErrorCode == "invalid_grant" || response.ErrorCode == "invalid_client" || response.ErrorCode == "unauthorized_client") {
			saved.View.State = "needs_login"
			saved.View.Message = "Google authorization or OAuth client is no longer valid. Check the client settings and reconnect in Accounts."
		} else {
			return "", fail("unavailable", "Google credentials could not be refreshed. Retry when the service is available.")
		}
	} else {
		if token.AccessToken != saved.Token.AccessToken {
			saved.View.LastRefreshAt = &now
		}
		saved.Token = token
		saved.View.Message = ""
	}
	next, err := store.Encode("account", "google", saved)
	if err != nil {
		return "", err
	}
	next.State = saved.View.State
	if err = e.State.Update(ctx, func(tx *store.Tx) error {
		if _, err := tx.Put(ctx, next, r.Version); err != nil {
			return err
		}
		if refreshErr != nil {
			return e.enqueueNotification(ctx, tx, notificationEvent{ID: model.ID(), Kind: "sign_in_required", AccountID: "google", Message: "Google Drive needs sign-in. Check Accounts."})
		}
		return nil
	}); err != nil {
		return "", err
	}
	if refreshErr != nil {
		e.Events.Publish(events.Change{Kind: "account", ID: "google"})
		return "", fail("needs_login", saved.View.Message)
	}
	return token.AccessToken, nil
}

func scopeIncludes(granted, wanted string) bool {
	for _, scope := range strings.Fields(granted) {
		if scope == wanted || scope == "https://www.googleapis.com/auth/drive" {
			return true
		}
	}
	return false
}
func (e *Engine) googleIdentity(ctx context.Context, token string) (string, string, error) {
	request, err := http.NewRequestWithContext(ctx, "GET", "https://www.googleapis.com/drive/v3/about?fields=user(displayName,emailAddress,permissionId)", nil)
	if err != nil {
		return "", "", err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := e.googleHTTP().Do(request)
	if err != nil {
		return "", "", fail("unavailable", "Google Drive account details could not be checked.")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return "", "", fail("needs_login", "Google Drive access was not granted or this account is unavailable.")
	}
	var value struct {
		User struct{ DisplayName, EmailAddress, PermissionID string }
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&value); err != nil || value.User.PermissionID == "" {
		return "", "", fail("unavailable", "Google did not return a usable Drive account identity.")
	}
	label := value.User.EmailAddress
	if label == "" {
		label = value.User.DisplayName
	}
	if label == "" {
		label = "Google Drive"
	}
	return value.User.PermissionID, label, nil
}
