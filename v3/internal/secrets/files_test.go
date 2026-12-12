package secrets

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPrivateSecretCreationIsExclusive(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "private", "admin.token")
	if err := Create(filename, []byte("original")); err != nil {
		t.Fatal(err)
	}
	if err := Create(filename, []byte("replacement")); err == nil {
		t.Fatal("existing secret was overwritten")
	}
	value, err := Read(filename, 100)
	if err != nil || string(value) != "original" {
		t.Fatalf("secret changed: %q %v", value, err)
	}
	if _, err = Read(filename, 3); err == nil {
		t.Fatal("oversize secret accepted")
	}
	if runtime.GOOS != "windows" {
		info, _ := os.Stat(filename)
		if info.Mode().Perm() != 0600 {
			t.Fatal("secret is readable by another Unix user")
		}
	}
}

func TestUnixRefusesGroupReadableSecret(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses a protected DACL at creation")
	}
	name := filepath.Join(t.TempDir(), "key")
	if err := Create(name, []byte("fixture")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(name, 0640); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(name, 100); err == nil {
		t.Fatal("group-readable key accepted")
	}
}
