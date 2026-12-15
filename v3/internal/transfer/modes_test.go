package transfer

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestOthersMayChangeWhatADownloadMakes(t *testing.T) {
	w, _, _ := setup(t)
	if err := w.Root.Mkdir("mine", 0750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"mine/#394 - Wine/Model/model.zip", "top.pdf"} {
		if _, err := w.Write(context.Background(), Spec{RunID: "run", RootID: "test", RelativePath: name}, strings.NewReader("data")); err != nil {
			t.Fatal(name, err)
		}
	}
	if runtime.GOOS == "windows" {
		return // Windows has no such rights; the writes above are the test there.
	}
	for name, want := range map[string]os.FileMode{
		"mine":                             0750, // it was there before, so its rights are the owner's choice
		"mine/#394 - Wine":                 0777,
		"mine/#394 - Wine/Model":           0777,
		"mine/#394 - Wine/Model/model.zip": 0666,
		"top.pdf":                          0666,
	} {
		info, err := w.Root.Stat(name)
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, want %v (%v)", name, info.Mode().Perm(), want, err)
		}
	}
}
