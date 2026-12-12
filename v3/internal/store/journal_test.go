package store_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

type interruptedJournal struct{ *store.Store }

func (j interruptedJournal) Put(ctx context.Context, i transfer.Intent) error {
	if i.State == "committed" {
		return errors.New("simulated process failure before database commit")
	}
	return j.Store.Put(ctx, i)
}

func TestRealJournalReconcilesFilesystemAfterRestart(t *testing.T) {
	ctx := context.Background()
	state := filepath.Join(t.TempDir(), "state3")
	dest := t.TempDir()
	key := make([]byte, 32)
	rand.Read(key)
	s, err := store.Open(ctx, state, key)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		t.Fatal(err)
	}
	w := transfer.Writer{Root: root, Journal: interruptedJournal{s}}
	_, err = w.Write(ctx, transfer.Spec{RunID: "crashed-run", RootID: "root", RelativePath: "model.zip"}, strings.NewReader("verified download"))
	if err == nil {
		t.Fatal("expected interrupted journal commit")
	}
	root.Close()
	s.Close()
	s, err = store.Open(ctx, state, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	root, err = os.OpenRoot(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	restarted := transfer.Writer{Root: root, Journal: s}
	if failures := restarted.Recover(ctx, "root"); len(failures) != 0 {
		t.Fatal(failures)
	}
	data, err := root.ReadFile("model.zip")
	if err != nil || string(data) != "verified download" {
		t.Fatalf("file not reconciled: %s %v", data, err)
	}
	rows, err := s.Scan(ctx, store.Query{Kind: "intent"})
	if err != nil || len(rows.Items) != 1 {
		t.Fatalf("lost journal: %+v %v", rows, err)
	}
	i, err := store.Decode[transfer.Intent](rows.Items[0])
	if err != nil || i.State != "cleaned" || i.Outcome != "committed" {
		t.Fatalf("incorrect durable result: %+v %v", i, err)
	}
}
