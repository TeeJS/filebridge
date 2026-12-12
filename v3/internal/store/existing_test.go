package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenExistingNeverInitializesAbsentState(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	key := make([]byte, 32)
	missing := filepath.Join(base, "missing-state3")
	if state, err := OpenExisting(ctx, missing, key); err == nil {
		state.Close()
		t.Fatal("missing directory was initialized")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("missing directory was created")
	}
	empty := filepath.Join(base, "empty-state3")
	if err := os.Mkdir(empty, 0700); err != nil {
		t.Fatal(err)
	}
	if state, err := OpenExisting(ctx, empty, key); err == nil {
		state.Close()
		t.Fatal("missing database was initialized")
	}
	if _, err := os.Stat(filepath.Join(empty, "state.db")); !os.IsNotExist(err) {
		t.Fatal("empty replacement was created")
	}
	state, err := Open(ctx, empty, key)
	if err != nil {
		t.Fatal("init could not create state", err)
	}
	if second, err := OpenExisting(ctx, empty, key); err == nil {
		second.Close()
		t.Fatal("exclusive lock bypassed")
	}
	if err = state.Close(); err != nil {
		t.Fatal(err)
	}
	state, err = OpenExisting(ctx, empty, key)
	if err != nil {
		t.Fatal("existing state could not be opened", err)
	}
	defer state.Close()
	if _, err = state.Get(ctx, "internal", "key-check"); err != nil {
		t.Fatal(err)
	}
}
