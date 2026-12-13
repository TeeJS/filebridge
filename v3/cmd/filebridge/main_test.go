package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/secrets"
)

func TestFirstStartCreatesEverythingOnceAndNeverRepairsPartialState(t *testing.T) {
	base := t.TempDir()
	value := options{data: filepath.Join(base, "state3"), key: filepath.Join(base, "keys", "state.key"), admin: filepath.Join(base, "keys", "admin.token"), listen: "127.0.0.1:0", zone: "UTC"}
	first, err := firstStart(context.Background(), value)
	if err != nil || !first {
		t.Fatalf("empty installation was not set up: %v", err)
	}
	before, err := secrets.Read(value.key, 32)
	if err != nil || len(before) != 32 {
		t.Fatal("key not initialized")
	}
	if token, err := secrets.Read(value.admin, 1024); err != nil || len(token) < 32 {
		t.Fatal("admin token not initialized")
	}
	if first, err = firstStart(context.Background(), value); err != nil || first {
		t.Fatal("an existing installation was set up again")
	}
	if err := initialize(context.Background(), value); err == nil {
		t.Fatal("second init accepted existing state")
	}
	after, _ := secrets.Read(value.key, 32)
	if string(before) != string(after) {
		t.Fatal("existing key changed")
	}
	// A database without its key is partial state: nothing is generated.
	if err := os.Remove(value.key); err != nil {
		t.Fatal(err)
	}
	if first, err = firstStart(context.Background(), value); err != nil || first {
		t.Fatal("partial state was treated as a new installation")
	}
	if err := serve(context.Background(), value); err == nil {
		t.Fatal("serve started without the key of an existing database")
	}
	if _, err := os.Stat(value.key); !os.IsNotExist(err) {
		t.Fatal("serve wrote a replacement key")
	}
}
func TestFailedFirstStartLeavesNothingBehind(t *testing.T) {
	base := t.TempDir()
	value := options{data: filepath.Join(base, "state3"), key: filepath.Join(base, "keys", "state.key"), admin: filepath.Join(base, "keys", "admin.token"), listen: "127.0.0.1:0", zone: "UTC"}
	// The database refuses a folder that holds a 2.x installation, after the key and token exist.
	if err := os.MkdirAll(value.data, 0700); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(value.data, "jobs.json")
	if err := os.WriteFile(blocker, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if first, err := firstStart(context.Background(), value); err == nil || !first {
		t.Fatal("a first start that could not create its database reported success")
	}
	for _, file := range []string{value.key, value.admin, filepath.Join(value.data, "state.db")} {
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatalf("a failed first start left %s behind", filepath.Base(file))
		}
	}
	// With the cause removed the next start is a normal first start.
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if first, err := firstStart(context.Background(), value); err != nil || !first {
		t.Fatalf("the retry was not a clean first start: %v", err)
	}
}
func TestWorkerTokenIsCreatedOnceAndKept(t *testing.T) {
	file := filepath.Join(t.TempDir(), "worker", "worker.token")
	if err := workerToken(file); err != nil {
		t.Fatal(err)
	}
	before, err := secrets.Read(file, 512)
	if err != nil || len(before) < 32 {
		t.Fatal("worker token not created")
	}
	if err := workerToken(file); err != nil {
		t.Fatal(err)
	}
	after, _ := secrets.Read(file, 512)
	if string(before) != string(after) {
		t.Fatal("existing worker token changed")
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

func TestDeploymentRootsJSONIsStrictAndPortable(t *testing.T) {
	path := t.TempDir()
	raw, _ := json.Marshal([]map[string]string{{"id": "pilot", "label": "Pilot models", "path": path}})
	roots, err := configuredRoots(nil, string(raw))
	if err != nil || len(roots) != 1 || roots[0].Path != path {
		t.Fatalf("roots JSON: %+v %v", roots, err)
	}
	for _, bad := range []string{`[{"id":"../escape","path":"/tmp"}]`, `[{"id":"pilot","path":"relative"}]`, `[{"id":"pilot","path":"/tmp","available":true}]`} {
		if _, err = configuredRoots(nil, bad); err == nil {
			t.Fatalf("unsafe roots JSON accepted: %s", bad)
		}
	}
}
