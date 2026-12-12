package auth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchedulerIdentityIsNotBearerOrOwnerAndSurvivesSerialization(t *testing.T) {
	secret := strings.Repeat("s", 64)
	key := make([]byte, 32)
	rand.Read(key)
	state, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state3"), key)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	m, err := New(state, "installation", strings.Repeat("a", 64), secret)
	if err != nil {
		t.Fatal(err)
	}
	p := m.Scheduler("job-one")
	if p.Can("jobs:run", "job-two") || p.Can("", "job-one") || p.Role == "admin" {
		t.Fatal("scheduler escaped job scope")
	}
	// Revalidate the serialized run principal after a process/token restart.
	data, _ := json.Marshal(p)
	var saved Principal
	json.Unmarshal(data, &saved)
	rotated, _ := New(state, "installation", strings.Repeat("b", 64), secret)
	current, err := rotated.Revalidate(context.Background(), saved)
	if err != nil || !current.Can("jobs:run", "job-one") {
		t.Fatal("rotation broke scheduler")
	}
	other, _ := New(state, "other-installation", strings.Repeat("b", 64), secret)
	if _, ok := other.scheduler(saved); ok {
		t.Fatal("identity crossed installation")
	}
	for _, token := range []string{secret, p.TokenHash} {
		if _, err := m.Authenticate(context.Background(), "Bearer "+token); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("internal identity accepted as bearer: %v", err)
		}
	}
	saved.TokenHash = strings.Repeat("0", 64)
	if _, ok := rotated.scheduler(saved); ok {
		t.Fatal("forged internal identity accepted")
	}
}
