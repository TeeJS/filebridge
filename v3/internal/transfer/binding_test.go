package transfer

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

var (
	bindingOld = RootBinding{Generation: 1, Hash: "old-marker-hash"}
	bindingNew = RootBinding{Generation: 2, Hash: "new-marker-hash"}
)

// countingReader records whether the source was ever asked for bytes.
type countingReader struct {
	source io.Reader
	reads  int
}

func (r *countingReader) Read(p []byte) (int, error) {
	r.reads++
	return r.source.Read(p)
}

// tree returns every file directly in the root with its exact contents.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, entry := range entries {
		data, err := os.ReadFile(dir + string(os.PathSeparator) + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[entry.Name()] = string(data)
	}
	return out
}

func sameTree(t *testing.T, got, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("files changed: got %v, want %v", got, want)
	}
	for name, content := range want {
		if got[name] != content {
			t.Fatalf("%s changed: got %q, want %q", name, got[name], content)
		}
	}
}

func onlyIntent(t *testing.T, j *testJournal) Intent {
	t.Helper()
	if len(j.items) != 1 {
		t.Fatalf("expected one intent, got %d", len(j.items))
	}
	for _, i := range j.items {
		return i
	}
	return Intent{}
}

func TestBindingMismatchIsRefusedBeforeTheSourceIsRead(t *testing.T) {
	for name, given := range map[string]RootBinding{"other enrollment": bindingOld, "no binding": {}, "same generation, other marker": {Generation: 2, Hash: "x"}} {
		t.Run(name, func(t *testing.T) {
			w, dir, j := setup(t)
			w.RootBinding = bindingNew
			source := &countingReader{source: strings.NewReader("new")}
			_, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "folder/file.zip", RootBinding: given}, source)
			if err == nil {
				t.Fatal("expected the write to be refused")
			}
			if source.reads != 0 {
				t.Fatalf("source was read %d times", source.reads)
			}
			if len(j.items) != 0 {
				t.Fatalf("journal was written: %+v", j.items)
			}
			if files := tree(t, dir); len(files) != 0 {
				t.Fatalf("destination was touched: %v", files)
			}
		})
	}
}

func TestMatchingBindingIsRecordedInTheIntent(t *testing.T) {
	w, _, j := setup(t)
	w.RootBinding = bindingNew
	result, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", RootBinding: bindingNew}, strings.NewReader("new"))
	if err != nil {
		t.Fatal(err)
	}
	assertContents(t, w.Root, "file.zip", "new")
	if got := j.items[result.IntentID].RootBinding; got != bindingNew {
		t.Fatalf("intent binding %+v", got)
	}
}

func TestRecoveryLeavesFilesOfAnotherBindingUntouched(t *testing.T) {
	cases := map[string]struct{ intent, writer RootBinding }{
		"re-enrolled":            {bindingOld, bindingNew},
		"legacy record":          {RootBinding{}, bindingNew},
		"binding without writer": {bindingOld, RootBinding{}},
	}
	for name, c := range cases {
		for _, phase := range []string{"partial", "prior-renamed", "new-renamed", "committed"} {
			t.Run(name+"/"+phase, func(t *testing.T) {
				w, dir, j := setup(t)
				w.RootBinding = c.writer
				i := Intent{ID: "aabbccddeeff00112233445566778899", RunID: "crashed", RootID: "test", RootBinding: c.intent, RelativePath: "file.zip", State: "writing"}
				switch phase {
				case "partial":
					w.Root.WriteFile("file.zip", []byte("old"), 0600)
					w.Root.WriteFile(i.stage(), []byte("half"), 0600)
				case "prior-renamed":
					i.State, i.SHA256 = "preserved", digest("new")
					w.Root.WriteFile(i.backup(), []byte("old"), 0600)
					w.Root.WriteFile(i.stage(), []byte("new"), 0600)
				case "new-renamed":
					i.State, i.SHA256 = "replacing", digest("new")
					w.Root.WriteFile(i.backup(), []byte("old"), 0600)
					w.Root.WriteFile("file.zip", []byte("new"), 0600)
				case "committed":
					i.State, i.Outcome, i.SHA256 = "committed", "committed", digest("new")
					w.Root.WriteFile(i.backup(), []byte("old"), 0600)
					w.Root.WriteFile("file.zip", []byte("new"), 0600)
				}
				j.items[i.ID] = i
				before := tree(t, dir)
				moves := 0
				w.rename = func(root *os.Root, old, next string) error {
					moves++
					return renameNoReplace(root, old, next)
				}
				if failures := w.Recover(context.Background(), "test"); len(failures) != 0 {
					t.Fatalf("a binding change must not fail the root: %v", failures)
				}
				sameTree(t, tree(t, dir), before)
				if moves != 0 {
					t.Fatalf("recovery moved %d files", moves)
				}
				saved := j.items[i.ID]
				if saved.State != "needs_review" || saved.Fault != BindingChangedFault || saved.RootBinding != c.intent || saved.Outcome != i.Outcome {
					t.Fatalf("unexpected intent: %+v", saved)
				}
				// The row is out of the pending set, so a second pass does nothing either.
				if failures := w.Recover(context.Background(), "test"); len(failures) != 0 {
					t.Fatal(failures)
				}
				sameTree(t, tree(t, dir), before)
				// New work under the active binding is not blocked by the old record.
				if _, err := w.Write(context.Background(), Spec{RunID: "next", RootID: "test", RelativePath: "other.zip", RootBinding: c.writer}, strings.NewReader("fresh")); err != nil {
					t.Fatal(err)
				}
				assertContents(t, w.Root, "other.zip", "fresh")
			})
		}
	}
}

func TestRecoveryUnderTheSameBindingBehavesAsBefore(t *testing.T) {
	w, dir, j := setup(t)
	w.RootBinding = bindingNew
	i := Intent{ID: "aabbccddeeff00112233445566778899", RunID: "crashed", RootID: "test", RootBinding: bindingNew, RelativePath: "file.zip", State: "preserved", SHA256: digest("new")}
	w.Root.WriteFile(i.backup(), []byte("old"), 0600)
	w.Root.WriteFile(i.stage(), []byte("new"), 0600)
	j.items[i.ID] = i
	if failures := w.Recover(context.Background(), "test"); len(failures) != 0 {
		t.Fatal(failures)
	}
	sameTree(t, tree(t, dir), map[string]string{"file.zip": "old"})
	if saved := j.items[i.ID]; saved.State != "cleaned" || saved.Outcome != "interrupted" {
		t.Fatalf("unexpected intent: %+v", saved)
	}
}

func TestRecoveryOfAnotherRootIgnoresTheBinding(t *testing.T) {
	w, dir, j := setup(t)
	w.RootBinding = bindingNew
	i := Intent{ID: "aabbccddeeff00112233445566778899", RunID: "crashed", RootID: "elsewhere", RootBinding: bindingOld, RelativePath: "file.zip", State: "writing"}
	j.items[i.ID] = i
	if failures := w.Recover(context.Background(), "test"); len(failures) != 0 {
		t.Fatal(failures)
	}
	if saved := j.items[i.ID]; saved.State != "writing" || saved.Fault != "" {
		t.Fatalf("another root's intent was changed: %+v", saved)
	}
	if files := tree(t, dir); len(files) != 0 {
		t.Fatalf("destination was touched: %v", files)
	}
}

func TestJournalFailureDuringBindingReviewIsAnError(t *testing.T) {
	w, dir, j := setup(t)
	w.RootBinding = bindingNew
	i := Intent{ID: "aabbccddeeff00112233445566778899", RunID: "crashed", RootID: "test", RootBinding: bindingOld, RelativePath: "file.zip", State: "preserved", SHA256: digest("new")}
	w.Root.WriteFile(i.backup(), []byte("old"), 0600)
	w.Root.WriteFile(i.stage(), []byte("new"), 0600)
	j.items[i.ID] = i
	before := tree(t, dir)
	j.fail = "needs_review"
	if failures := w.Recover(context.Background(), "test"); len(failures) != 1 {
		t.Fatalf("expected the journal failure to be reported: %v", failures)
	}
	sameTree(t, tree(t, dir), before)
	if saved := j.items[i.ID]; saved.State != "preserved" {
		t.Fatalf("intent changed without a durable save: %+v", saved)
	}
}

func TestPublishRefusalBeforeThePriorFileIsMoved(t *testing.T) {
	w, dir, j := setup(t)
	w.Root.WriteFile("file.zip", []byte("good"), 0600)
	previous, _ := Inspect(w.Root, "file.zip")
	moves := 0
	w.rename = func(root *os.Root, old, next string) error {
		moves++
		return renameNoReplace(root, old, next)
	}
	calls := 0
	spec := Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous, BeforePublish: func(context.Context) error {
		calls++
		return errors.New("authority was withdrawn; see https://example.test/secret?token=abc")
	}}
	result, err := w.Write(context.Background(), spec, strings.NewReader("new"))
	if !errors.Is(err, ErrPublishRefused) {
		t.Fatalf("expected a publication refusal, got %v", err)
	}
	if strings.Contains(err.Error(), "token=abc") {
		t.Fatalf("refusal text was not scrubbed: %v", err)
	}
	if calls != 1 || moves != 0 {
		t.Fatalf("calls %d, moves %d", calls, moves)
	}
	saved := onlyIntent(t, j)
	if saved.ID != result.IntentID || saved.State != "verified" || saved.Outcome != "" || saved.Fault == "" {
		t.Fatalf("unexpected intent: %+v", saved)
	}
	// The prior file keeps its name; only the verified stage was added.
	sameTree(t, tree(t, dir), map[string]string{"file.zip": "good", ".filebridge3-" + saved.ID + ".part": "new"})
	// A later recovery under the same binding removes the stage and nothing else.
	if failures := w.Recover(context.Background(), "test"); len(failures) != 0 {
		t.Fatal(failures)
	}
	sameTree(t, tree(t, dir), map[string]string{"file.zip": "good"})
}

func TestPublishRefusalBeforeTheFinalPublication(t *testing.T) {
	for _, replacing := range []bool{true, false} {
		name := "new file"
		if replacing {
			name = "replacement"
		}
		t.Run(name, func(t *testing.T) {
			w, dir, j := setup(t)
			var previous Destination
			if replacing {
				w.Root.WriteFile("file.zip", []byte("good"), 0600)
				previous, _ = Inspect(w.Root, "file.zip")
			}
			calls := 0
			var atSecondCall map[string]string
			spec := Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous, BeforePublish: func(context.Context) error {
				calls++
				if calls < 2 {
					return nil
				}
				atSecondCall = tree(t, dir)
				return errors.New("the destination is no longer the approved one")
			}}
			_, err := w.Write(context.Background(), spec, strings.NewReader("new"))
			if !errors.Is(err, ErrPublishRefused) {
				t.Fatalf("expected a publication refusal, got %v", err)
			}
			if calls != 2 {
				t.Fatalf("callback ran %d times", calls)
			}
			saved := onlyIntent(t, j)
			stage, backup := ".filebridge3-"+saved.ID+".part", ".filebridge3-"+saved.ID+".backup"
			want := map[string]string{stage: "new"}
			wantState := "replacing"
			if replacing {
				want[backup] = "good"
				wantState = "preserved"
			}
			// Nothing was published, and nothing was put back or removed after the refusal.
			sameTree(t, atSecondCall, want)
			sameTree(t, tree(t, dir), want)
			if saved.State != wantState || saved.Outcome != "" || saved.Fault == "" {
				t.Fatalf("unexpected intent: %+v", saved)
			}
			// A later recovery under the same binding restores the prior name.
			if failures := w.Recover(context.Background(), "test"); len(failures) != 0 {
				t.Fatal(failures)
			}
			after := map[string]string{}
			if replacing {
				after["file.zip"] = "good"
			}
			sameTree(t, tree(t, dir), after)
		})
	}
}

func TestPublishCallbackRunsTwiceAtTheAgreedPoints(t *testing.T) {
	w, dir, _ := setup(t)
	w.Root.WriteFile("file.zip", []byte("good"), 0600)
	previous, _ := Inspect(w.Root, "file.zip")
	var seen []map[string]string
	spec := Spec{RunID: "run", RootID: "test", RelativePath: "file.zip", Destination: previous, BeforePublish: func(context.Context) error {
		seen = append(seen, tree(t, dir))
		return nil
	}}
	result, err := w.Write(context.Background(), spec, strings.NewReader("new"))
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("callback ran %d times", len(seen))
	}
	stage, backup := ".filebridge3-"+result.IntentID+".part", ".filebridge3-"+result.IntentID+".backup"
	// First: verified stage beside the untouched prior file, no probe yet.
	sameTree(t, seen[0], map[string]string{"file.zip": "good", stage: "new"})
	// Second: prior file preserved, final name still free.
	sameTree(t, seen[1], map[string]string{backup: "good", stage: "new"})
	sameTree(t, tree(t, dir), map[string]string{"file.zip": "new"})
}
