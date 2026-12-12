package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fixtureStore(t *testing.T) (*Store, string, []byte) {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "state3")
	key := make([]byte, 32)
	rand.Read(key)
	s, err := Open(context.Background(), directory, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, directory, key
}

func TestEncryptedStateSurvivesRestartAndRejectsWrongKey(t *testing.T) {
	s, directory, key := fixtureStore(t)
	ctx := context.Background()
	r, _ := Encode("job", "one", map[string]string{"source": "https://example.test/?token=SECRET_SIGNED_TOKEN"})
	if err := s.Update(ctx, func(tx *Tx) error { _, err := tx.Put(ctx, r, 0); return err }); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, _ := os.ReadFile(filepath.Join(directory, "state.db"+suffix))
		if bytes.Contains(data, []byte("SECRET_SIGNED_TOKEN")) {
			t.Fatal("secret stored in plaintext")
		}
	}
	wrong := make([]byte, 32)
	rand.Read(wrong)
	if bad, err := Open(ctx, directory, wrong); err == nil {
		bad.Close()
		t.Fatal("accepted incorrect state key")
	}
	reopened, err := Open(ctx, directory, key)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.Get(ctx, "job", "one")
	if err != nil || !bytes.Contains(got.Payload, []byte("SECRET_SIGNED_TOKEN")) {
		t.Fatalf("state did not survive restart: %s, %v", got.Payload, err)
	}
}

func TestSingleInstanceAndCorruptionFailClosed(t *testing.T) {
	s, directory, key := fixtureStore(t)
	ctx := context.Background()
	if duplicate, err := Open(ctx, directory, key); err == nil {
		duplicate.Close()
		t.Fatal("second engine obtained the same data directory")
	}
	s.Close()
	if err := os.WriteFile(filepath.Join(directory, "state.db"), []byte("NOT A DATABASE"), 0600); err != nil {
		t.Fatal(err)
	}
	if damaged, err := Open(ctx, directory, key); err == nil {
		damaged.Close()
		t.Fatal("silently accepted a corrupt database")
	}
	content, _ := os.ReadFile(filepath.Join(directory, "state.db"))
	if !bytes.Equal(content, []byte("NOT A DATABASE")) {
		t.Fatal("overwrote corrupt state with an empty database")
	}
}

func TestRevisionAndRequestIDProtectMutations(t *testing.T) {
	s, _, _ := fixtureStore(t)
	ctx := context.Background()
	r, _ := Encode("run", "one", map[string]string{"state": "queued"})
	r.RequestKey = "job-one/request-one"
	if err := s.Update(ctx, func(tx *Tx) error { _, err := tx.Put(ctx, r, 0); return err }); err != nil {
		t.Fatal(err)
	}
	r.ID = "two"
	if err := s.Update(ctx, func(tx *Tx) error { _, err := tx.Put(ctx, r, 0); return err }); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate request was accepted: %v", err)
	}
	r.ID = "one"
	if err := s.Update(ctx, func(tx *Tx) error { _, err := tx.Put(ctx, r, 9); return err }); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale revision was accepted: %v", err)
	}
	if err := s.Update(ctx, func(tx *Tx) error { _, err := tx.Put(ctx, r, 1); return err }); err != nil {
		t.Fatal(err)
	}
	got, err := s.ByRequest(ctx, "run", r.RequestKey)
	if err != nil || got.Version != 2 || got.ID != "one" {
		t.Fatalf("request lookup lost identity: %+v %v", got, err)
	}
}

func TestTransactionRollbackDoesNotLeaveHalfAnApproval(t *testing.T) {
	s, _, _ := fixtureStore(t)
	ctx := context.Background()
	intentional := errors.New("queue insert failed")
	err := s.Update(ctx, func(tx *Tx) error {
		r, _ := Encode("proposal", "p", map[string]string{"state": "applied"})
		if _, err := tx.Put(ctx, r, 0); err != nil {
			return err
		}
		return intentional
	})
	if !errors.Is(err, intentional) {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "proposal", "p"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("partial transaction survived: %v", err)
	}
}

func TestLegacyDirectoryIsNeverInitialized(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "other-name")
	os.Mkdir(directory, 0700)
	os.WriteFile(filepath.Join(directory, "jobs.json"), []byte("existing jobs"), 0600)
	if s, err := Open(context.Background(), directory, make([]byte, 32)); err == nil {
		s.Close()
		t.Fatal("accepted legacy data")
	}
	if _, err := os.Stat(filepath.Join(directory, "state.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created database in legacy directory")
	}
}

func TestTransactionRequestLookupDoesNotReenterStore(t *testing.T) {
	s, _, _ := fixtureStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.Update(ctx, func(tx *Tx) error {
		r, _ := Encode("run", "r1", map[string]string{"state": "queued"})
		r.RequestKey = "opaque-request-hash"
		if _, err := tx.Put(ctx, r, 0); err != nil {
			return err
		}
		found, err := tx.ByRequest(ctx, "run", r.RequestKey)
		if err != nil {
			return err
		}
		if found.ID != "r1" {
			t.Fatal("wrong request identity")
		}
		r.ID = "r2"
		if _, err := tx.Put(ctx, r, 0); !errors.Is(err, ErrDuplicateRequest) {
			t.Fatalf("expected duplicate request classification, got %v", err)
		}
		r.ID = "r1"
		r.RequestKey = "different-request"
		if _, err := tx.Put(ctx, r, 0); !errors.Is(err, ErrDuplicateID) {
			t.Fatalf("expected duplicate ID classification, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
