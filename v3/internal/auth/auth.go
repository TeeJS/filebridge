package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

var ErrUnauthorized = errors.New("sign in with a valid access token")
var ErrForbidden = errors.New("this credential does not permit that operation")
var GrantableScopes = []string{"jobs:read", "jobs:propose", "jobs:run", "runs:read", "proposals:read", "accounts:read"}

type Principal struct {
	model.Session
	CredentialID string
	TokenHash    string
}

func (p Principal) HasScope(scope string) bool {
	if p.Role == "admin" {
		return true
	}
	found := false
	for _, allowed := range p.Scopes {
		if allowed == scope {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	return true
}
func (p Principal) Can(scope, jobID string) bool {
	if !p.HasScope(scope) {
		return false
	}
	if p.Role == "admin" || len(p.JobIDs) == 0 {
		return true
	}
	if jobID == "" {
		return false
	}
	for _, id := range p.JobIDs {
		if id == jobID {
			return true
		}
	}
	return false
}

type storedCredential struct {
	View model.Credential `json:"view"`
	Hash string           `json:"hash"`
}
type Manager struct {
	State         *store.Store
	InstanceID    string
	adminHash     string
	schedulerHash string
}

func New(state *store.Store, instanceID, managementToken string, schedulerSecret ...string) (*Manager, error) {
	if len(managementToken) < 32 {
		return nil, errors.New("management token must contain at least 32 characters")
	}
	m := &Manager{State: state, InstanceID: instanceID, adminHash: Hash(managementToken)}
	if len(schedulerSecret) > 0 {
		if len(schedulerSecret) != 1 || len(schedulerSecret[0]) < 32 {
			return nil, errors.New("internal scheduler secret is invalid")
		}
		m.schedulerHash = Hash(schedulerSecret[0])
	}
	return m, nil
}

// Scheduler is an internal, job-bound identity. Authenticate never looks up its
// hash, so it cannot be used as an HTTP bearer or grant owner approval.
func (m *Manager) Scheduler(jobID string) Principal {
	return Principal{Session: model.Session{Role: "system", Name: "Scheduler", Scopes: []string{"jobs:propose", "jobs:run"}, JobIDs: []string{jobID}, InstanceID: m.InstanceID}, CredentialID: "scheduler:" + jobID, TokenHash: m.schedulerHash}
}
func (m *Manager) scheduler(prior Principal) (Principal, bool) {
	if m.schedulerHash == "" || prior.Role != "system" || prior.InstanceID != m.InstanceID || len(prior.JobIDs) != 1 || prior.JobIDs[0] == "" || prior.CredentialID != "scheduler:"+prior.JobIDs[0] || subtle.ConstantTimeCompare([]byte(prior.TokenHash), []byte(m.schedulerHash)) != 1 {
		return Principal{}, false
	}
	return m.Scheduler(prior.JobIDs[0]), true
}
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
func GenerateToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "fb3_" + hex.EncodeToString(b[:]), nil
}

func (m *Manager) Authenticate(ctx context.Context, header string) (Principal, error) {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return Principal{}, ErrUnauthorized
	}
	return m.fromHash(ctx, Hash(parts[1]))
}

type requestReader interface {
	ByRequest(context.Context, string, string) (store.Record, error)
}

func (m *Manager) fromHash(ctx context.Context, hash string) (Principal, error) {
	return m.lookup(ctx, m.State, hash)
}
func (m *Manager) ownerFromHash(hash string) (Principal, bool) {
	if subtle.ConstantTimeCompare([]byte(hash), []byte(m.adminHash)) != 1 {
		return Principal{}, false
	}
	return Principal{Session: model.Session{Role: "admin", Name: "Owner", Scopes: []string{"*"}, JobIDs: []string{}, InstanceID: m.InstanceID}, CredentialID: "management", TokenHash: hash}, true
}
func (m *Manager) lookup(ctx context.Context, reader requestReader, hash string) (Principal, error) {
	if owner, ok := m.ownerFromHash(hash); ok {
		return owner, nil
	}
	r, err := reader.ByRequest(ctx, "credential", hash)
	if err != nil {
		return Principal{}, ErrUnauthorized
	}
	if r.State != "active" {
		return Principal{}, ErrUnauthorized
	}
	credential, err := store.Decode[storedCredential](r)
	if err != nil {
		return Principal{}, ErrUnauthorized
	}
	if credential.View.Revoked || (credential.View.ExpiresAt != nil && !time.Now().Before(*credential.View.ExpiresAt)) || subtle.ConstantTimeCompare([]byte(credential.Hash), []byte(hash)) != 1 {
		return Principal{}, ErrUnauthorized
	}
	role := "viewer"
	for _, scope := range credential.View.Scopes {
		if scope == "jobs:propose" || scope == "jobs:run" {
			role = "agent"
		}
	}
	return Principal{Session: model.Session{Role: role, Name: credential.View.Name, Scopes: credential.View.Scopes, JobIDs: credential.View.JobIDs, InstanceID: m.InstanceID}, CredentialID: credential.View.ID, TokenHash: hash}, nil
}
func (m *Manager) Revalidate(ctx context.Context, prior Principal) (Principal, error) {
	if current, ok := m.scheduler(prior); ok {
		return current, nil
	}
	current, err := m.fromHash(ctx, prior.TokenHash)
	if err != nil || current.CredentialID != prior.CredentialID {
		return Principal{}, ErrUnauthorized
	}
	return current, nil
}
func (m *Manager) RevalidateTx(ctx context.Context, tx *store.Tx, prior Principal) (Principal, error) {
	if current, ok := m.scheduler(prior); ok {
		return current, nil
	}
	current, err := m.lookup(ctx, tx, prior.TokenHash)
	if err != nil || current.CredentialID != prior.CredentialID {
		return Principal{}, ErrUnauthorized
	}
	return current, nil
}

func (m *Manager) Create(ctx context.Context, name string, scopes, jobIDs []string, expires *time.Time) (model.Credential, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return model.Credential{}, "", errors.New("enter a credential name of at most 80 characters")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return model.Credential{}, "", errors.New("credential name contains a control character")
		}
	}
	if len(scopes) == 0 {
		return model.Credential{}, "", errors.New("select at least one scope")
	}
	seen := map[string]bool{}
	clean := []string{}
	for _, scope := range scopes {
		valid := false
		for _, allowed := range GrantableScopes {
			if scope == allowed {
				valid = true
			}
		}
		if !valid {
			return model.Credential{}, "", errors.New("credential scope is not grantable")
		}
		if !seen[scope] {
			clean = append(clean, scope)
			seen[scope] = true
		}
	}
	if expires != nil && !expires.After(time.Now()) {
		return model.Credential{}, "", errors.New("credential expiry must be in the future")
	}
	if jobIDs == nil {
		jobIDs = []string{}
	}
	view := model.Credential{ID: model.ID(), Name: name, Scopes: clean, JobIDs: jobIDs, CreatedAt: time.Now().UTC(), ExpiresAt: expires}
	token, err := GenerateToken()
	if err != nil {
		return view, "", err
	}
	hash := Hash(token)
	r, err := store.Encode("credential", view.ID, storedCredential{View: view, Hash: hash})
	if err != nil {
		return view, "", err
	}
	r.RequestKey = hash
	r.State = "active"
	err = m.State.Update(ctx, func(tx *store.Tx) error {
		rows, err := tx.Scan(ctx, store.Query{Kind: "credential", State: "active", Limit: 1})
		if err != nil {
			return err
		}
		if rows.Total >= 1000 {
			return errors.New("this installation already has 1,000 active credentials; revoke unused credentials first")
		}
		_, err = tx.Put(ctx, r, 0)
		return err
	})
	if err != nil {
		return view, "", err
	}
	return view, token, nil
}
func (m *Manager) List(ctx context.Context) ([]model.Credential, error) {
	rows, err := m.State.Scan(ctx, store.Query{Kind: "credential", Limit: 10000})
	if err != nil {
		return nil, err
	}
	out := []model.Credential{}
	for _, r := range rows.Items {
		credential, err := store.Decode[storedCredential](r)
		if err != nil {
			return nil, err
		}
		out = append(out, credential.View)
	}
	return out, nil
}
func (m *Manager) Revoke(ctx context.Context, id string) error {
	return m.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "credential", id)
		if err != nil {
			return err
		}
		credential, err := store.Decode[storedCredential](r)
		if err != nil {
			return err
		}
		if credential.View.Revoked {
			return nil
		}
		credential.View.Revoked = true
		next, err := store.Encode("credential", id, credential)
		if err != nil {
			return err
		}
		next.State = "revoked"
		next.State = "revoked"
		_, err = tx.Put(ctx, next, r.Version)
		return err
	})
}
