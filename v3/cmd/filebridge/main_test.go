package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/secrets"
)

func TestInitializeRefusesExistingSecretsAndServeNeverCreatesMissingKey(t *testing.T) {
	base := t.TempDir()
	value := options{data: filepath.Join(base, "state3"), key: filepath.Join(base, "secrets", "state.key"), admin: filepath.Join(base, "state3", "admin.token"), listen: "127.0.0.1:0", zone: "UTC"}
	if err := serve(context.Background(), value); err == nil {
		t.Fatal("serve generated a missing key")
	}
	if _, err := os.Stat(value.key); !os.IsNotExist(err) {
		t.Fatal("serve wrote a secret")
	}
	if err := initialize(context.Background(), value); err != nil {
		t.Fatal(err)
	}
	before, err := secrets.Read(value.key, 32)
	if err != nil || len(before) != 32 {
		t.Fatal("key not initialized")
	}
	if err := initialize(context.Background(), value); err == nil {
		t.Fatal("second init accepted existing state")
	}
	after, _ := secrets.Read(value.key, 32)
	if string(before) != string(after) {
		t.Fatal("existing key changed")
	}
}
func TestParseSeparatesStateAndKeyAndRefusesLegacy(t *testing.T) {
	base := t.TempDir()
	state := filepath.Join(base, "state3")
	for _, args := range [][]string{{"--data-dir", state, "--key-file", filepath.Join(state, "key")}, {"--data-dir", filepath.Join(base, "FileBridge"), "--key-file", filepath.Join(base, "key")}} {
		if _, err := parse("serve", args); err == nil {
			t.Fatal("unsafe installation paths accepted")
		}
	}
	if _, err := parse("serve", []string{"--data-dir", state, "--key-file", filepath.Join(base, "key"), "--time-zone", "Local"}); err == nil {
		t.Fatal("machine-dependent timezone accepted")
	}
}
