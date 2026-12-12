package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/secrets"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// These tests drive root-enroll and root-reenroll only through run, as an owner
// would from a shell. Every path is inside t.TempDir; nothing is served or launched.

const rootMarker = ".filebridge3-root"

type install struct {
	base, data, key, admin, dest string
}

// newInstall lays out a fresh, initialized 3.0 state with one empty destination.
func newInstall(t *testing.T) install {
	t.Helper()
	for _, name := range []string{"FILEBRIDGE_DATA_DIR", "FILEBRIDGE_KEY_FILE", "FILEBRIDGE_ADMIN_TOKEN_FILE", "FILEBRIDGE_ROOTS_JSON", "FILEBRIDGE_PUBLIC_URL", "FILEBRIDGE_WORKER_URL", "FILEBRIDGE_WORKER_TOKEN_FILE", "FILEBRIDGE_WORKER_SPOOL"} {
		t.Setenv(name, "")
	}
	t.Setenv("FILEBRIDGE_TIME_ZONE", "UTC")
	base := t.TempDir()
	in := install{base: base, data: filepath.Join(base, "state3"), key: filepath.Join(base, "secrets", "state.key"), admin: filepath.Join(base, "secrets", "admin.token"), dest: filepath.Join(base, "destination")}
	if err := os.Mkdir(in.dest, 0755); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"init", "--data-dir", in.data, "--key-file", in.key, "--admin-token-file", in.admin}); err != nil {
		t.Fatalf("init: %v", err)
	}
	return in
}

// command builds the arguments for one root command. An empty confirm leaves the flag out.
func (in install) command(name, rootID, path, confirm string) []string {
	args := []string{name, "--data-dir", in.data, "--key-file", in.key, "--admin-token-file", in.admin, "--root", rootID + "=" + path}
	if confirm != "" {
		args = append(args, "--confirm-root", confirm)
	}
	return args
}

func (in install) enroll(t *testing.T) error {
	t.Helper()
	return run(context.Background(), in.command("root-enroll", "pilot", in.dest, "pilot"))
}

func (in install) reenroll(t *testing.T) error {
	t.Helper()
	return run(context.Background(), in.command("root-reenroll", "pilot", in.dest, "pilot"))
}

// entry is everything a test can see of one name without following links.
type entry struct {
	exists  bool
	mode    os.FileMode
	size    int64
	mtime   time.Time
	content string
}

func look(t *testing.T, path string) entry {
	t.Helper()
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return entry{}
	}
	if err != nil {
		t.Fatal(err)
	}
	out := entry{exists: true, mode: info.Mode(), size: info.Size(), mtime: info.ModTime()}
	switch {
	case info.Mode().IsRegular():
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		out.content = string(data)
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			t.Fatal(err)
		}
		out.content = target
	case info.IsDir():
		out.content = strings.Join(names(t, path), "\n")
		// A directory's size and time are not compared; its listing is.
		out.size, out.mtime = 0, time.Time{}
	}
	return out
}

func unchanged(t *testing.T, path string, before entry) {
	t.Helper()
	after := look(t, path)
	if after.exists != before.exists || after.mode != before.mode || after.size != before.size || !after.mtime.Equal(before.mtime) || after.content != before.content {
		t.Fatalf("%s changed:\n before %+v\n after  %+v", path, before, after)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func mustFail(t *testing.T, err error, what string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s was accepted", what)
	}
}

// age moves a file's times into the past, so that any rewrite shows as a newer time.
func age(t *testing.T, path string) {
	t.Helper()
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func TestRootCommandsNeedExplicitConfirmationOfAKnownRoot(t *testing.T) {
	in := newInstall(t)
	for _, name := range []string{"root-enroll", "root-reenroll"} {
		for what, args := range map[string][]string{
			"no confirmation":              in.command(name, "pilot", in.dest, ""),
			"confirmation of another root": in.command(name, "pilot", in.dest, "other"),
			"confirmation in another case": in.command(name, "pilot", in.dest, "Pilot"),
			"no root configured":           {name, "--data-dir", in.data, "--key-file", in.key, "--admin-token-file", in.admin, "--confirm-root", "pilot"},
			"invalid root id":              in.command(name, "../pilot", in.dest, "../pilot"),
			"relative root path":           in.command(name, "pilot", "destination", "pilot"),
			"positional argument":          append(in.command(name, "pilot", in.dest, "pilot"), "extra"),
		} {
			mustFail(t, run(context.Background(), args), name+": "+what)
			if got := names(t, in.dest); len(got) != 0 {
				t.Fatalf("%s: %s wrote into the destination: %v", name, what, got)
			}
		}
	}
	// Only the confirmed root is enrolled when several are configured.
	second := filepath.Join(in.base, "second")
	if err := os.Mkdir(second, 0755); err != nil {
		t.Fatal(err)
	}
	args := append(in.command("root-enroll", "pilot", in.dest, "pilot"), "--root", "second="+second)
	if err := run(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if !look(t, filepath.Join(in.dest, rootMarker)).exists {
		t.Fatal("the confirmed root has no marker")
	}
	if got := names(t, second); len(got) != 0 {
		t.Fatalf("an unconfirmed root was written: %v", got)
	}
}

func TestRootEnrollNeedsInitializedStateAndOwnerSecrets(t *testing.T) {
	in := newInstall(t)
	fresh := filepath.Join(in.base, "never-initialized")
	freshKey := filepath.Join(in.base, "other-secrets", "state.key")
	freshAdmin := filepath.Join(in.base, "other-secrets", "admin.token")
	for _, name := range []string{"root-enroll", "root-reenroll"} {
		args := []string{name, "--data-dir", fresh, "--key-file", freshKey, "--admin-token-file", freshAdmin, "--root", "pilot=" + in.dest, "--confirm-root", "pilot"}
		mustFail(t, run(context.Background(), args), name+" on uninitialized state")
		for _, path := range []string{fresh, freshKey, freshAdmin, filepath.Join(in.base, "other-secrets")} {
			if look(t, path).exists {
				t.Fatalf("%s created %s", name, path)
			}
		}
		// Initialized state, but the management token file is missing.
		args = []string{name, "--data-dir", in.data, "--key-file", in.key, "--admin-token-file", freshAdmin, "--root", "pilot=" + in.dest, "--confirm-root", "pilot"}
		mustFail(t, run(context.Background(), args), name+" without the management token file")
		if look(t, freshAdmin).exists {
			t.Fatalf("%s created a management token", name)
		}
		// Initialized state, but the key file is missing.
		args = []string{name, "--data-dir", in.data, "--key-file", freshKey, "--admin-token-file", in.admin, "--root", "pilot=" + in.dest, "--confirm-root", "pilot"}
		mustFail(t, run(context.Background(), args), name+" without the key file")
		if look(t, freshKey).exists {
			t.Fatalf("%s created a key", name)
		}
	}
	if got := names(t, in.dest); len(got) != 0 {
		t.Fatalf("destination was written: %v", got)
	}
}

func TestRootEnrollRefusesAWrongKey(t *testing.T) {
	in := newInstall(t)
	wrong := filepath.Join(in.base, "wrong-secrets", "state.key")
	if err := secrets.Create(wrong, bytes.Repeat([]byte{0x5a}, 32)); err != nil {
		t.Fatal(err)
	}
	stateBefore := look(t, filepath.Join(in.data, "state.db"))
	for _, name := range []string{"root-enroll", "root-reenroll"} {
		args := []string{name, "--data-dir", in.data, "--key-file", wrong, "--admin-token-file", in.admin, "--root", "pilot=" + in.dest, "--confirm-root", "pilot"}
		mustFail(t, run(context.Background(), args), name+" with a wrong key")
	}
	if got := names(t, in.dest); len(got) != 0 {
		t.Fatalf("destination was written: %v", got)
	}
	if !look(t, filepath.Join(in.data, "state.db")).exists || !stateBefore.exists {
		t.Fatal("state database is gone")
	}
	// The right key still works afterwards.
	if err := in.enroll(t); err != nil {
		t.Fatal(err)
	}
}

func TestRootEnrollRefusesWhileTheStateLockIsHeld(t *testing.T) {
	in := newInstall(t)
	key, err := secrets.Read(in.key, 32)
	if err != nil {
		t.Fatal(err)
	}
	held, err := store.Open(context.Background(), in.data, key)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	t.Cleanup(func() {
		if !released {
			held.Close()
		}
	})
	mustFail(t, in.enroll(t), "enrollment beside a running engine")
	mustFail(t, in.reenroll(t), "re-enrollment beside a running engine")
	if got := names(t, in.dest); len(got) != 0 {
		t.Fatalf("destination was written while the lock was held: %v", got)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	released = true
	if err := in.enroll(t); err != nil {
		t.Fatalf("enrollment after the lock was released: %v", err)
	}
}

func TestRootEnrollRefusesADestinationThatIsNotAPlainExistingDirectory(t *testing.T) {
	in := newInstall(t)
	missing := filepath.Join(in.base, "not-mounted", "share")
	for _, name := range []string{"root-enroll", "root-reenroll"} {
		mustFail(t, run(context.Background(), in.command(name, "pilot", missing, "pilot")), name+" of a missing destination")
		if look(t, filepath.Join(in.base, "not-mounted")).exists {
			t.Fatalf("%s created the missing destination", name)
		}
	}
	file := filepath.Join(in.base, "a-file")
	if err := os.WriteFile(file, []byte("not a directory"), 0644); err != nil {
		t.Fatal(err)
	}
	before := look(t, file)
	mustFail(t, run(context.Background(), in.command("root-enroll", "pilot", file, "pilot")), "a file as destination")
	unchanged(t, file, before)

	link := filepath.Join(in.base, "link-to-destination")
	if err := os.Symlink(in.dest, link); err != nil {
		t.Skipf("symbolic links are not available here: %v", err)
	}
	mustFail(t, run(context.Background(), in.command("root-enroll", "pilot", link, "pilot")), "a symbolic link as destination")
	if got := names(t, in.dest); len(got) != 0 {
		t.Fatalf("enrollment wrote through a link: %v", got)
	}
}

func TestRootEnrollNeverTouchesAMarkerItDidNotWrite(t *testing.T) {
	plant := map[string]func(t *testing.T, path string){
		"foreign": func(t *testing.T, path string) {
			writeFile(t, path, `{"format":1,"kind":"filebridge-destination-root","instanceId":"someone-else","rootId":"pilot"}`)
		},
		"other text": func(t *testing.T, path string) { writeFile(t, path, "keep this file\n") },
		"torn":       func(t *testing.T, path string) { writeFile(t, path, `{"format":1,"ki`) },
		"empty":      func(t *testing.T, path string) { writeFile(t, path, "") },
		"oversize":   func(t *testing.T, path string) { writeFile(t, path, strings.Repeat("x", 64<<10)) },
		"directory": func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(path, "inside"), "kept")
		},
		"symbolic link": func(t *testing.T, path string) {
			target := filepath.Join(filepath.Dir(filepath.Dir(path)), "link-target")
			writeFile(t, target, "target kept")
			if err := os.Symlink(target, path); err != nil {
				t.Skipf("symbolic links are not available here: %v", err)
			}
		},
	}
	for what, plantMarker := range plant {
		t.Run(what, func(t *testing.T) {
			in := newInstall(t)
			marker := filepath.Join(in.dest, rootMarker)
			plantMarker(t, marker)
			if what != "directory" && what != "symbolic link" {
				age(t, marker)
			}
			before := look(t, marker)
			target := look(t, filepath.Join(in.base, "link-target"))
			var inside entry
			if what == "directory" {
				inside = look(t, filepath.Join(marker, "inside"))
			}
			for round := 0; round < 2; round++ {
				mustFail(t, in.enroll(t), "enrollment over a "+what+" marker")
				mustFail(t, in.reenroll(t), "re-enrollment over a "+what+" marker")
				unchanged(t, marker, before)
				unchanged(t, filepath.Join(in.base, "link-target"), target)
				if what == "directory" {
					unchanged(t, filepath.Join(marker, "inside"), inside)
				}
				if got := names(t, in.dest); len(got) != 1 || got[0] != rootMarker {
					t.Fatalf("destination holds %v", got)
				}
			}
		})
	}
}

func TestRootEnrollWritesOneMarkerAndRepeatingItChangesNothing(t *testing.T) {
	in := newInstall(t)
	writeFile(t, filepath.Join(in.dest, "existing.zip"), "already here")
	existing := look(t, filepath.Join(in.dest, "existing.zip"))
	if err := in.enroll(t); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(in.dest, rootMarker)
	written := look(t, marker)
	if !written.exists || !written.mode.IsRegular() || written.size == 0 || written.size > 512 {
		t.Fatalf("unexpected marker: %+v", written)
	}
	if got := names(t, in.dest); len(got) != 2 {
		t.Fatalf("enrollment left extra files: %v", got)
	}
	unchanged(t, filepath.Join(in.dest, "existing.zip"), existing)
	// The marker is readable by anyone who can read the share: it must hold no secret
	// and say nothing about where things are on this machine.
	key, _ := secrets.Read(in.key, 32)
	token, _ := secrets.Read(in.admin, 1024)
	for what, secret := range map[string]string{"state key": string(key), "management token": strings.TrimSpace(string(token)), "destination path": in.dest, "state path": in.data, "temp directory": in.base} {
		if secret != "" && strings.Contains(written.content, secret) {
			t.Fatalf("marker contains the %s", what)
		}
	}
	// A repeat is a no-op: same bytes, and the file is not rewritten.
	age(t, marker)
	aged := look(t, marker)
	for round := 0; round < 2; round++ {
		if err := in.enroll(t); err != nil {
			t.Fatalf("repeated enrollment: %v", err)
		}
		unchanged(t, marker, aged)
	}
	if got := names(t, in.dest); len(got) != 2 {
		t.Fatalf("repeat left extra files: %v", got)
	}
	// The same directory cannot be enrolled under a second root id.
	mustFail(t, run(context.Background(), in.command("root-enroll", "second", in.dest, "second")), "a second root id for an enrolled directory")
	unchanged(t, marker, aged)
}

func TestRootReenrollNeedsABindingAndAnAbsentMarker(t *testing.T) {
	in := newInstall(t)
	marker := filepath.Join(in.dest, rootMarker)
	// Never enrolled: there is nothing to re-enroll.
	mustFail(t, in.reenroll(t), "re-enrollment of a root that was never enrolled")
	if look(t, marker).exists {
		t.Fatal("re-enrollment enrolled a new root")
	}
	if err := in.enroll(t); err != nil {
		t.Fatal(err)
	}
	age(t, marker)
	first := look(t, marker)
	// Marker present: refused and preserved, however often it is tried.
	for round := 0; round < 2; round++ {
		mustFail(t, in.reenroll(t), "re-enrollment over a present marker")
		unchanged(t, marker, first)
	}
	// The owner removes the marker deliberately (here: the test, in its own directory).
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	// Plain enrollment must not quietly put a marker back: an enrolled root without
	// its marker is what an unmounted share looks like.
	mustFail(t, in.enroll(t), "enrollment of an enrolled root whose marker is absent")
	if look(t, marker).exists {
		t.Fatal("enrollment restored a missing marker")
	}
	if err := in.reenroll(t); err != nil {
		t.Fatalf("re-enrollment with the marker absent: %v", err)
	}
	second := look(t, marker)
	if !second.exists || !second.mode.IsRegular() || second.size == 0 || second.size > 512 {
		t.Fatalf("unexpected marker: %+v", second)
	}
	if second.content == first.content {
		t.Fatal("re-enrollment reused the old marker bytes")
	}
	// The new enrollment is the active one: repeating enroll is a no-op, and a
	// further re-enrollment is refused while the marker is there.
	age(t, marker)
	aged := look(t, marker)
	if err := in.enroll(t); err != nil {
		t.Fatalf("enrollment after re-enrollment: %v", err)
	}
	unchanged(t, marker, aged)
	mustFail(t, in.reenroll(t), "a second re-enrollment over a present marker")
	unchanged(t, marker, aged)
	// The old marker is foreign now. Put back, it is refused and preserved.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	writeFile(t, marker, first.content)
	age(t, marker)
	old := look(t, marker)
	mustFail(t, in.enroll(t), "enrollment over the previous generation's marker")
	mustFail(t, in.reenroll(t), "re-enrollment over the previous generation's marker")
	unchanged(t, marker, old)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}
