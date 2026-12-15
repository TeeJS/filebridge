package drive

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/model"
)

type tree map[string][]File

func (tree) Metadata(_ context.Context, id, _ string) (File, error) {
	return File{ID: id, Name: "Source", MIME: FolderMIME}, nil
}
func (t tree) Children(_ context.Context, id, _ string) ([]File, error) { return t[id], nil }
func (tree) Open(context.Context, File) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func planNames(t *testing.T, directory string, source tree) (string, Plan) {
	t.Helper()
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	job := model.JobDraft{RelativeDestination: "models", Compare: model.Compare{Mode: "changed", Size: true}}
	plan, err := PlanDrive(context.Background(), source, root, job, "root", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, copy := range plan.Copies {
		got = append(got, copy.RelativePath+"="+copy.File.ID)
	}
	return strings.Join(got, " "), plan
}

func TestFilesWithOneNameAreAllKeptAndExactCopiesOnce(t *testing.T) {
	file := func(id, name, sum string) File {
		return File{ID: id, Name: name, MIME: "image/jpeg", Size: "3", MD5: sum}
	}
	got, plan := planNames(t, t.TempDir(), tree{"root": {
		file("c", "Exploded.jpg", "two"), file("b", "Exploded.jpg", "one"), file("a", "exploded.jpg", "ONE"),
		file("d", "Exploded (2).jpg", "three"), file("e", "Plain.jpg", "one"),
		// Without a checksum nothing proves that two files are the same.
		file("f", "x", ""), file("g", "x", ""),
	}})
	want := "models/Exploded (2).jpg=d models/Exploded (3).jpg=c models/exploded.jpg=a models/Plain.jpg=e models/x=f models/x (2)=g"
	if got != want || len(plan.Errors) != 0 {
		t.Fatalf("got  %s\nwant %s\n%v", got, want, plan.Errors)
	}
}

func TestAFolderThatExistsInOtherCapitalsIsUsed(t *testing.T) {
	directory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(directory, "models", "Slade helmet and armor"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "models", "Slade helmet and armor", "have.jpg"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	got, plan := planNames(t, directory, tree{
		"root": {{ID: "dir", Name: "Slade Helmet and Armor", MIME: FolderMIME}},
		"dir":  {{ID: "a", Name: "Have.jpg", Size: "3", MD5: "x"}, {ID: "b", Name: "New.jpg", Size: "3", MD5: "y"}},
	})
	if got != "models/Slade helmet and armor/New.jpg=b" || plan.Unchanged != 1 || len(plan.Errors) != 0 {
		t.Fatal(got, plan.Unchanged, plan.Errors)
	}
}
