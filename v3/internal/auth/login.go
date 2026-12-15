package auth

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/TeeJS/filebridge/v3/internal/store"
)

// SessionLife is how long a sign-in lasts. Using it renews it, at most once a day.
const SessionLife = 30 * 24 * time.Hour
const sessionRenewAfter = 24 * time.Hour

const loginKind, loginID, sessionKind = "owner_login", "main", "owner_session"

// hashRounds follows the usual advice for PBKDF2 with SHA-256. It is stored with each
// password, so a later change does not lock anyone out. Tests lower it.
var hashRounds = 600_000

var ErrLogin = errors.New("the username or password is not right")

// LoginProblem explains why a new username or password cannot be used.
type LoginProblem struct{ Field, Message string }

func (p *LoginProblem) Error() string { return p.Message }

type ownerLogin struct {
	Username   string
	Salt, Hash []byte
	Rounds     int
	ChangedAt  time.Time
}
type ownerSession struct{ CreatedAt, ExpiresAt time.Time }

func hashPassword(password string, salt []byte, rounds int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, rounds, 32)
}

func (m *Manager) owner() Principal {
	p, _ := m.ownerFromHash(m.adminHash)
	return p
}

// LoginConfigured reports whether a username and password have been set.
func (m *Manager) LoginConfigured(ctx context.Context) (bool, error) {
	_, err := m.State.Get(ctx, loginKind, loginID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Username returns the owner's saved username.
func (m *Manager) Username(ctx context.Context) (string, error) {
	row, err := m.State.Get(ctx, loginKind, loginID)
	if err != nil {
		return "", err
	}
	login, err := store.Decode[ownerLogin](row)
	return login.Username, err
}

// SetLogin saves the owner's username and password, ends every sign-in there is and
// returns a new one for the browser that asked.
func (m *Manager) SetLogin(ctx context.Context, username, password string) (string, time.Time, error) {
	username = strings.TrimSpace(username)
	if username == "" || len(username) > 80 || !utf8.ValidString(username) || strings.ContainsFunc(username, unicode.IsControl) {
		return "", time.Time{}, &LoginProblem{"username", "Enter a username of at most 80 characters."}
	}
	if utf8.RuneCountInString(password) < 8 || len(password) > 1000 {
		return "", time.Time{}, &LoginProblem{"password", "Use a password of at least 8 characters."}
	}
	login := ownerLogin{Username: username, Salt: make([]byte, 16), Rounds: hashRounds, ChangedAt: time.Now().UTC()}
	if _, err := rand.Read(login.Salt); err != nil {
		return "", time.Time{}, err
	}
	var err error
	if login.Hash, err = hashPassword(password, login.Salt, login.Rounds); err != nil {
		return "", time.Time{}, err
	}
	token, row, expires, err := newSession()
	if err != nil {
		return "", time.Time{}, err
	}
	err = m.State.Update(ctx, func(tx *store.Tx) error {
		old, err := tx.Get(ctx, loginKind, loginID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		next, err := store.Encode(loginKind, loginID, login)
		if err != nil {
			return err
		}
		if _, err = tx.Put(ctx, next, old.Version); err != nil {
			return err
		}
		if err = endSessions(ctx, tx, func(ownerSession) bool { return true }); err != nil {
			return err
		}
		_, err = tx.Put(ctx, row, 0)
		return err
	})
	return token, expires, err
}

// Login checks the username and password and starts a sign-in.
func (m *Manager) Login(ctx context.Context, username, password string) (string, time.Time, error) {
	row, err := m.State.Get(ctx, loginKind, loginID)
	if errors.Is(err, store.ErrNotFound) {
		return "", time.Time{}, ErrLogin
	}
	if err != nil {
		return "", time.Time{}, err
	}
	login, err := store.Decode[ownerLogin](row)
	if err != nil {
		return "", time.Time{}, err
	}
	if len(password) > 1000 {
		return "", time.Time{}, ErrLogin
	}
	// The password is checked for a wrong username too, so that timing tells nothing.
	hash, err := hashPassword(password, login.Salt, login.Rounds)
	if err != nil {
		return "", time.Time{}, err
	}
	right := subtle.ConstantTimeCompare(hash, login.Hash) == 1
	if !strings.EqualFold(strings.TrimSpace(username), login.Username) || !right {
		return "", time.Time{}, ErrLogin
	}
	token, session, expires, err := newSession()
	if err != nil {
		return "", time.Time{}, err
	}
	err = m.State.Update(ctx, func(tx *store.Tx) error {
		// A password changed in the meantime must not let the old one in.
		current, err := tx.Get(ctx, loginKind, loginID)
		if err != nil || current.Version != row.Version {
			return ErrLogin
		}
		now := time.Now()
		if err = endSessions(ctx, tx, func(s ownerSession) bool { return !now.Before(s.ExpiresAt) }); err != nil {
			return err
		}
		_, err = tx.Put(ctx, session, 0)
		return err
	})
	return token, expires, err
}

// Session returns the owner for a sign-in. A non-zero time means it was renewed until
// then. The principal is the owner's own, not the sign-in's: work the owner started
// must not stop because the owner signed out.
func (m *Manager) Session(ctx context.Context, token string) (Principal, time.Time, error) {
	id := Hash(token)
	row, err := m.State.Get(ctx, sessionKind, id)
	if errors.Is(err, store.ErrNotFound) {
		return Principal{}, time.Time{}, ErrUnauthorized
	}
	if err != nil {
		return Principal{}, time.Time{}, err
	}
	session, err := store.Decode[ownerSession](row)
	if err != nil {
		return Principal{}, time.Time{}, err
	}
	now := time.Now().UTC()
	if !now.Before(session.ExpiresAt) {
		return Principal{}, time.Time{}, ErrUnauthorized
	}
	if session.ExpiresAt.Sub(now) > SessionLife-sessionRenewAfter {
		return m.owner(), time.Time{}, nil
	}
	session.ExpiresAt = now.Add(SessionLife)
	next, err := store.Encode(sessionKind, id, session)
	if err != nil {
		return Principal{}, time.Time{}, err
	}
	err = m.State.Update(ctx, func(tx *store.Tx) error {
		_, err := tx.Put(ctx, next, row.Version)
		return err
	})
	if errors.Is(err, store.ErrConflict) {
		return m.owner(), time.Time{}, nil // another request renewed it just now
	}
	if err != nil {
		return Principal{}, time.Time{}, err
	}
	return m.owner(), session.ExpiresAt, nil
}

// Logout ends one sign-in, or every one when token is empty.
func (m *Manager) Logout(ctx context.Context, token string) error {
	return m.State.Update(ctx, func(tx *store.Tx) error {
		if token == "" {
			return endSessions(ctx, tx, func(ownerSession) bool { return true })
		}
		row, err := tx.Get(ctx, sessionKind, Hash(token))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return tx.Delete(ctx, sessionKind, row.ID, row.Version)
	})
}

func newSession() (string, store.Record, time.Time, error) {
	token, err := GenerateToken()
	if err != nil {
		return "", store.Record{}, time.Time{}, err
	}
	now := time.Now().UTC()
	expires := now.Add(SessionLife)
	row, err := store.Encode(sessionKind, Hash(token), ownerSession{CreatedAt: now, ExpiresAt: expires})
	return token, row, expires, err
}

func endSessions(ctx context.Context, tx *store.Tx, which func(ownerSession) bool) error {
	rows, err := tx.Scan(ctx, store.Query{Kind: sessionKind, Limit: 100000})
	if err != nil {
		return err
	}
	for _, row := range rows.Items {
		session, err := store.Decode[ownerSession](row)
		if err != nil || which(session) {
			if err = tx.Delete(ctx, sessionKind, row.ID, row.Version); err != nil {
				return err
			}
		}
	}
	return nil
}
