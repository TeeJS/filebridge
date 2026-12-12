package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"path/filepath"
	"strings"
	"testing"
)

func TestScopedCredentialCannotApproveOrEscapeJobsAndRevokesImmediately(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	rand.Read(key)
	state, err := store.Open(ctx, filepath.Join(t.TempDir(), "state3"), key)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	m, err := New(state, "instance", strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	view, token, err := m.Create(ctx, "Pilot agent", []string{"jobs:read", "jobs:propose", "jobs:run"}, []string{"job-one"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := m.Authenticate(ctx, "Bearer "+token)
	if err != nil {
		t.Fatal(err)
	}
	if p.Role != "agent" || !p.Can("jobs:propose", "job-one") || p.Can("jobs:propose", "job-two") || p.Can("approvals:approve", "job-one") {
		t.Fatalf("incorrect grants: %+v", p.Session)
	}
	if !p.HasScope("jobs:read") || p.Can("jobs:read", "") {
		t.Fatal("list scope was confused with authorization for an unspecified job")
	}
	if err := m.Revoke(ctx, view.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Revalidate(ctx, p); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked credential still active: %v", err)
	}
	if _, _, err := m.Create(ctx, "Overpowered", []string{"*"}, nil, nil); err == nil {
		t.Fatal("issued an admin credential through the scoped endpoint")
	}
}

func TestCredentialIndexMustRemainActiveEvenWithValidPayload(t *testing.T) {
	ctx := context.Background()
	state, err := store.Open(ctx, filepath.Join(t.TempDir(), "state3"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	manager, err := New(state, "fixture", strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	credential, token, err := manager.Create(ctx, "reader", []string{"jobs:read"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := manager.Authenticate(ctx, "Bearer "+token)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"revoked", "unknown", ""} {
		err = state.Update(ctx, func(tx *store.Tx) error {
			row, err := tx.Get(ctx, "credential", credential.ID)
			if err != nil {
				return err
			}
			row.State = status
			_, err = tx.Put(ctx, row, row.Version)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = manager.Authenticate(ctx, "Bearer "+token); !errors.Is(err, ErrUnauthorized) {
			t.Fatal("inactive index accepted valid credential payload", status, err)
		}
		if _, err = manager.Revalidate(ctx, principal); !errors.Is(err, ErrUnauthorized) {
			t.Fatal("inactive index revalidated", status, err)
		}
	}
}
