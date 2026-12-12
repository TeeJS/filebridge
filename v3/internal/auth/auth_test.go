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
