package auth

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/store"
)

func testManager(t *testing.T) *Manager {
	t.Helper()
	old := hashRounds
	hashRounds = 10
	t.Cleanup(func() { hashRounds = old })
	state, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state3"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	m, err := New(state, "instance", strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestLoginSessions(t *testing.T) {
	m, ctx := testManager(t), context.Background()
	if configured, err := m.LoginConfigured(ctx); err != nil || configured {
		t.Fatal("a new installation claims to have a password", err)
	}
	if _, _, err := m.Login(ctx, "", ""); !errors.Is(err, ErrLogin) {
		t.Fatal("signed in before a password was set", err)
	}
	first, _, err := m.SetLogin(ctx, " Owner ", "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if configured, err := m.LoginConfigured(ctx); err != nil || !configured {
		t.Fatal("password not recorded", err)
	}
	for _, wrong := range [][2]string{{"owner", "correct hors"}, {"owner", ""}, {"other", "correct horse"}, {"owner", "Correct horse"}} {
		if _, _, err := m.Login(ctx, wrong[0], wrong[1]); !errors.Is(err, ErrLogin) {
			t.Fatalf("signed in with %q: %v", wrong, err)
		}
	}
	second, expires, err := m.Login(ctx, "owner", "correct horse")
	if err != nil || time.Until(expires) < SessionLife-time.Minute {
		t.Fatal(expires, err)
	}
	for _, token := range []string{first, second} {
		p, renewed, err := m.Session(ctx, token)
		if err != nil || p.Role != "admin" || p.CredentialID != "management" || !renewed.IsZero() {
			t.Fatalf("session: %+v %v %v", p, renewed, err)
		}
		// Work started in this sign-in is checked again later, and must outlive it.
		if _, err = m.Revalidate(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	p, _, _ := m.Session(ctx, second)
	if err = m.Logout(ctx, second); err != nil {
		t.Fatal(err)
	}
	if _, _, err = m.Session(ctx, second); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("signed-out browser still works", err)
	}
	if _, _, err = m.Session(ctx, first); err != nil {
		t.Fatal("signing out one browser signed out another", err)
	}
	if _, err = m.Revalidate(ctx, p); err != nil {
		t.Fatal("signing out stopped work the owner had started", err)
	}
	if _, err = m.Authenticate(ctx, "Bearer "+first); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("a sign-in cookie works as an API token", err)
	}
	// A new password ends every earlier sign-in.
	third, _, err := m.SetLogin(ctx, "owner", "another password")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = m.Session(ctx, first); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("an old sign-in survived a new password", err)
	}
	if _, _, err = m.Login(ctx, "owner", "correct horse"); !errors.Is(err, ErrLogin) {
		t.Fatal("the old password still works", err)
	}
	if err = m.Logout(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err = m.Session(ctx, third); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("sign out everywhere left a sign-in", err)
	}
	if _, err = m.Authenticate(ctx, "Bearer "+strings.Repeat("a", 64)); err != nil {
		t.Fatal("the admin token stopped working", err)
	}
}

func TestLoginRefusesUnusableValues(t *testing.T) {
	m, ctx := testManager(t), context.Background()
	for _, bad := range []struct{ name, password, field string }{{"", "long enough", "username"}, {"a\nb", "long enough", "username"}, {"owner", "short", "password"}} {
		var problem *LoginProblem
		if _, _, err := m.SetLogin(ctx, bad.name, bad.password); !errors.As(err, &problem) || problem.Field != bad.field {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if configured, _ := m.LoginConfigured(ctx); configured {
		t.Fatal("a refused password was saved")
	}
}

func TestSessionRenewsWithUseAndExpiresWithout(t *testing.T) {
	m, ctx := testManager(t), context.Background()
	token, _, err := m.SetLogin(ctx, "owner", "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	age := func(left time.Duration) {
		t.Helper()
		err := m.State.Update(ctx, func(tx *store.Tx) error {
			row, err := tx.Get(ctx, sessionKind, Hash(token))
			if err != nil {
				return err
			}
			next, err := store.Encode(sessionKind, row.ID, ownerSession{ExpiresAt: time.Now().Add(left)})
			if err != nil {
				return err
			}
			_, err = tx.Put(ctx, next, row.Version)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	age(5 * 24 * time.Hour)
	if _, renewed, err := m.Session(ctx, token); err != nil || time.Until(renewed) < SessionLife-time.Minute {
		t.Fatal("a sign-in in use was not renewed", renewed, err)
	}
	if _, renewed, err := m.Session(ctx, token); err != nil || !renewed.IsZero() {
		t.Fatal("renewed again at once", renewed, err)
	}
	age(-time.Second)
	if _, _, err := m.Session(ctx, token); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("an expired sign-in works", err)
	}
}
