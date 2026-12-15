package engine

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/netguard"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"golang.org/x/oauth2"
)

// The OneDrive sign-in keeps the same records as the Google one, under its own names.
const (
	oneDriveID         = "onedrive"
	oneDriveConfigKind = "onedrive_config"
	OneDriveCallback   = "/api/v1/oauth/onedrive/callback"
)

var microsoftClientID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
var microsoftSignIn = netguard.Policy{Hosts: []string{"login.microsoftonline.com", "graph.microsoft.com"}}

// "consumers" is the sign-in for personal Microsoft accounts only.
func microsoftOAuth(v googleSettings) *oauth2.Config {
	const base = "https://login.microsoftonline.com/consumers/oauth2/v2.0/"
	return &oauth2.Config{ClientID: v.ClientID, ClientSecret: v.ClientSecret, RedirectURL: v.RedirectURL, Scopes: []string{"Files.Read.All", "offline_access"}, Endpoint: oauth2.Endpoint{AuthURL: base + "authorize", TokenURL: base + "token", AuthStyle: oauth2.AuthStyleInParams}}
}

func (e *Engine) oneDriveSettings(ctx context.Context) (googleSettings, error) {
	r, err := e.State.Get(ctx, oneDriveConfigKind, "main")
	if errors.Is(err, store.ErrNotFound) {
		return googleSettings{}, nil
	}
	if err != nil {
		return googleSettings{}, err
	}
	return store.Decode[googleSettings](r)
}

func (e *Engine) oneDriveConfig(ctx context.Context) (model.GoogleConfig, error) {
	v, err := e.oneDriveSettings(ctx)
	return model.GoogleConfig{ClientID: v.ClientID, ClientSecretSet: v.ClientSecret != "", RedirectURL: v.RedirectURL}, err
}

func (e *Engine) SaveOneDriveConfig(ctx context.Context, p auth.Principal, input GoogleConfigInput) (model.GoogleConfig, error) {
	if err := e.admin(ctx, p); err != nil {
		return model.GoogleConfig{}, err
	}
	input.ClientID, input.ClientSecret, input.RedirectURL = strings.TrimSpace(input.ClientID), strings.TrimSpace(input.ClientSecret), strings.TrimSpace(input.RedirectURL)
	fields := map[string]string{}
	if !microsoftClientID.MatchString(input.ClientID) {
		fields["clientId"] = "Use the Application (client) ID from the app registration: 32 letters and digits with dashes."
	}
	callback, err := url.Parse(input.RedirectURL)
	if err != nil || callback.Scheme != "https" || callback.User != nil || callback.Host == "" || callback.RawQuery != "" || callback.Fragment != "" || callback.Path != OneDriveCallback {
		fields["redirectUrl"] = "Use the registered HTTPS address ending in " + OneDriveCallback + "."
	} else if e.Options.PublicURL != "" && input.RedirectURL != strings.TrimRight(e.Options.PublicURL, "/")+OneDriveCallback {
		fields["redirectUrl"] = "The address must match this installation's configured public URL."
	}
	if len(input.ClientSecret) > 4096 {
		fields["clientSecret"] = "The client secret is too long."
	} else if microsoftClientID.MatchString(input.ClientSecret) {
		fields["clientSecret"] = "That is the secret's ID. Use the text in the Value column; Microsoft shows it only once."
	}
	if len(fields) > 0 {
		return model.GoogleConfig{}, validation(fields)
	}
	e.oauthMu.Lock()
	defer e.oauthMu.Unlock()
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		old, err := tx.Get(ctx, oneDriveConfigKind, "main")
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		previous := googleSettings{}
		if err == nil {
			if previous, err = store.Decode[googleSettings](old); err != nil {
				return err
			}
		}
		secret := input.ClientSecret
		if secret == "" && strings.EqualFold(previous.ClientID, input.ClientID) {
			secret = previous.ClientSecret
		}
		if secret == "" {
			return validation(map[string]string{"clientSecret": "Enter the client secret for this client ID."})
		}
		next, err := store.Encode(oneDriveConfigKind, "main", googleSettings{ClientID: input.ClientID, ClientSecret: secret, RedirectURL: input.RedirectURL})
		if err != nil {
			return err
		}
		if _, err = tx.Put(ctx, next, old.Version); err != nil {
			return err
		}
		if previous.ClientID != "" && !strings.EqualFold(previous.ClientID, input.ClientID) {
			return disconnectOneDriveTx(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return model.GoogleConfig{}, err
	}
	e.Events.Publish(events.Change{Kind: "account", ID: oneDriveID})
	return e.oneDriveConfig(ctx)
}

func (e *Engine) ConnectOneDrive(ctx context.Context, p auth.Principal) (ConnectResult, error) {
	if err := e.admin(ctx, p); err != nil {
		return ConnectResult{}, err
	}
	v, err := e.oneDriveSettings(ctx)
	if err != nil {
		return ConnectResult{}, err
	}
	if v.ClientID == "" || v.ClientSecret == "" {
		return ConnectResult{}, fail("validation", "Enter the Microsoft app's client ID and secret first.")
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
	address := microsoftOAuth(v).AuthCodeURL(raw, oauth2.SetAuthURLParam("prompt", "select_account"), oauth2.S256ChallengeOption(state.Verifier))
	return ConnectResult{URL: address, ExpiresAt: state.ExpiresAt, BrowserBinding: binding}, nil
}

func (e *Engine) CompleteOneDrive(ctx context.Context, rawState, code, binding string) error {
	if rawState == "" || len(rawState) > 200 || code == "" || len(code) > 8192 || binding == "" || len(binding) > 200 {
		return fail("validation", "The Microsoft sign-in answer is incomplete.")
	}
	e.oauthMu.Lock()
	defer e.oauthMu.Unlock()
	var state oauthState
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "oauth_state", auth.Hash(rawState))
		if err != nil {
			return fail("validation", "This sign-in request is invalid or expired.")
		}
		if state, err = store.Decode[oauthState](r); err != nil {
			return err
		}
		if state.Used || !time.Now().Before(state.ExpiresAt) {
			return fail("validation", "This sign-in request has expired or was already used.")
		}
		if subtle.ConstantTimeCompare([]byte(state.BindingHash), []byte(auth.Hash(binding))) != 1 {
			return fail("validation", "This answer belongs to another browser. Start sign-in again here.")
		}
		if _, err = e.Auth.RevalidateTx(ctx, tx, state.Principal); err != nil {
			return err
		}
		return tx.Delete(ctx, r.Kind, r.ID, r.Version)
	})
	if err != nil {
		return err
	}
	v, err := e.oneDriveSettings(ctx)
	if err != nil {
		return err
	}
	if v.ClientID != state.ClientID || v.RedirectURL != state.RedirectURL {
		return fail("validation", "The Microsoft app settings changed; start sign-in again.")
	}
	bounded, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	client := e.oneDriveHTTP(microsoftSignIn)
	token, err := microsoftOAuth(v).Exchange(context.WithValue(bounded, oauth2.HTTPClient, client), code, oauth2.VerifierOption(state.Verifier))
	if err != nil {
		return fail("needs_login", "Microsoft could not complete the sign-in. Check the client secret and its expiry date, then start again.")
	}
	if token.RefreshToken == "" {
		return fail("needs_login", "Microsoft did not allow staying signed in. Connect again and accept all permissions.")
	}
	if granted, ok := token.Extra("scope").(string); ok && !strings.Contains(strings.ToLower(granted), "files.read") {
		return fail("needs_login", "Reading OneDrive files was not allowed. Connect again and accept all permissions.")
	}
	identity, label, err := oneDriveIdentity(bounded, client, token.AccessToken)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	account := googleAccount{View: model.Account{ID: oneDriveID, Provider: "onedrive", Label: label, State: "connected", LastCheckedAt: &now, LastRefreshAt: &now}, Token: token, ClientID: v.ClientID, IdentityID: identity}
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		if _, err := e.Auth.RevalidateTx(ctx, tx, state.Principal); err != nil {
			return err
		}
		old, err := tx.Get(ctx, "account", oneDriveID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil {
			previous, err := store.Decode[googleAccount](old)
			if err != nil {
				return err
			}
			if previous.IdentityID != "" && previous.IdentityID != identity && previous.View.State != "disconnected" {
				return fail("oauth_account_changed", "A different Microsoft account was chosen. Disconnect the current one before switching.")
			}
		}
		next, err := store.Encode("account", oneDriveID, account)
		if err != nil {
			return err
		}
		next.State = "connected"
		_, err = tx.Put(ctx, next, old.Version)
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "account", ID: oneDriveID})
	}
	return err
}

// oneDriveIdentity names the connected account by its drive, which needs no permission
// beyond reading files.
func oneDriveIdentity(ctx context.Context, client *http.Client, token string) (string, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://graph.microsoft.com/v1.0/me/drive?$select=id,driveType,owner", nil)
	if err != nil {
		return "", "", err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(request)
	if err != nil {
		return "", "", fail("unavailable", "The OneDrive account could not be checked. Try again.")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", "", fail("needs_login", "This Microsoft account has no OneDrive, or reading it was not allowed.")
	}
	var value struct {
		ID    string `json:"id"`
		Owner struct {
			User struct {
				DisplayName string `json:"displayName"`
				Email       string `json:"email"`
			} `json:"user"`
		} `json:"owner"`
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&value); err != nil || value.ID == "" {
		return "", "", fail("unavailable", "Microsoft did not say which OneDrive this is. Try again.")
	}
	label := "OneDrive"
	if name := value.Owner.User.Email; name != "" {
		label += " (" + name + ")"
	} else if name = value.Owner.User.DisplayName; name != "" {
		label += " (" + name + ")"
	}
	return strings.ToLower(value.ID), label, nil
}

func disconnectOneDriveTx(ctx context.Context, tx *store.Tx) error {
	old, err := tx.Get(ctx, "account", oneDriveID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	next, err := store.Encode("account", oneDriveID, googleAccount{View: disconnectedOneDrive()})
	if err != nil {
		return err
	}
	next.State = "disconnected"
	_, err = tx.Put(ctx, next, old.Version)
	return err
}

func disconnectedOneDrive() model.Account {
	return model.Account{ID: oneDriveID, Provider: "onedrive", Label: "OneDrive", State: "disconnected"}
}

// DisconnectOneDrive forgets the sign-in here. Microsoft offers no way for an app to
// withdraw a personal account's permission; the owner can do that at Microsoft.
func (e *Engine) DisconnectOneDrive(ctx context.Context, p auth.Principal) error {
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	e.oauthMu.Lock()
	defer e.oauthMu.Unlock()
	err := e.State.Update(ctx, func(tx *store.Tx) error { return disconnectOneDriveTx(ctx, tx) })
	if err == nil {
		e.Events.Publish(events.Change{Kind: "account", ID: oneDriveID})
	}
	return err
}

func (e *Engine) oneDriveToken(ctx context.Context) (string, error) {
	return e.oneDriveAccessToken(ctx, false)
}
func (e *Engine) forceOneDriveToken(ctx context.Context) (string, error) {
	return e.oneDriveAccessToken(ctx, true)
}

// oneDriveAccessToken renews the sign-in when needed. Microsoft replaces the refresh
// token at every renewal, so the new one is saved before the access token is used.
func (e *Engine) oneDriveAccessToken(ctx context.Context, force bool) (string, error) {
	e.oauthMu.Lock()
	defer e.oauthMu.Unlock()
	r, err := e.State.Get(ctx, "account", oneDriveID)
	if errors.Is(err, store.ErrNotFound) {
		return "", fail("needs_login", "Connect OneDrive in Accounts.")
	}
	if err != nil {
		return "", err
	}
	saved, err := store.Decode[googleAccount](r)
	if err != nil {
		return "", err
	}
	if saved.Token == nil || saved.View.State != "connected" {
		return "", fail("needs_login", "Reconnect OneDrive in Accounts.")
	}
	v, err := e.oneDriveSettings(ctx)
	if err != nil {
		return "", err
	}
	if saved.ClientID != v.ClientID {
		return "", fail("needs_login", "The Microsoft app changed; reconnect OneDrive in Accounts.")
	}
	if saved.Token.Valid() && !force {
		return saved.Token.AccessToken, nil
	}
	old := *saved.Token
	old.Expiry = time.Now().Add(-time.Minute)
	bounded, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	token, refreshErr := microsoftOAuth(v).TokenSource(context.WithValue(bounded, oauth2.HTTPClient, e.oneDriveHTTP(microsoftSignIn)), &old).Token()
	now := time.Now().UTC()
	saved.View.LastCheckedAt = &now
	if refreshErr != nil {
		var response *oauth2.RetrieveError
		if !errors.As(refreshErr, &response) || (response.ErrorCode != "invalid_grant" && response.ErrorCode != "invalid_client" && response.ErrorCode != "unauthorized_client" && response.ErrorCode != "interaction_required") {
			return "", fail("unavailable", "The OneDrive sign-in could not be renewed. Try again later.")
		}
		saved.View.State = "needs_login"
		saved.View.Message = "Microsoft no longer accepts this sign-in. Reconnect in Accounts; if that fails, the app's client secret may have expired."
	} else {
		saved.Token, saved.View.Message, saved.View.LastRefreshAt = token, "", &now
	}
	next, err := store.Encode("account", oneDriveID, saved)
	if err != nil {
		return "", err
	}
	next.State = saved.View.State
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		if _, err := tx.Put(ctx, next, r.Version); err != nil {
			return err
		}
		if refreshErr != nil {
			return e.enqueueNotification(ctx, tx, notificationEvent{ID: model.ID(), Kind: "sign_in_required", AccountID: oneDriveID, Message: "OneDrive needs sign-in. Check Accounts."})
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if refreshErr != nil {
		e.Events.Publish(events.Change{Kind: "account", ID: oneDriveID})
		return "", fail("needs_login", saved.View.Message)
	}
	return token.AccessToken, nil
}
