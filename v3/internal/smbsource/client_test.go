package smbsource

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/drive"
)

var written = time.Date(2026, 12, 1, 10, 0, 0, 123456700, time.UTC)

// fakeShare holds a folder "models" and can lose its connection.
type fakeShare struct {
	items  map[string][]entry
	data   string
	lost   bool
	closed int
	// grown is the size reported once the file has been read.
	grown int64
}

func (f *fakeShare) Close() { f.closed++ }
func (f *fakeShare) Stat(_ context.Context, name string) (entry, error) {
	if f.lost {
		return entry{}, &drive.Error{Code: "unavailable", Message: "lost"}
	}
	if _, found := f.items[name]; !found {
		return entry{}, &drive.Error{Code: "not_found", Message: "missing"}
	}
	return entry{Name: name, Folder: true}, nil
}
func (f *fakeShare) List(_ context.Context, name string) ([]entry, error) {
	if f.lost {
		return nil, &drive.Error{Code: "unavailable", Message: "lost"}
	}
	return f.items[name], nil
}
func (f *fakeShare) Open(context.Context, string) (file, error) {
	return &fakeFile{Reader: strings.NewReader(f.data), share: f}, nil
}

type fakeFile struct {
	*strings.Reader
	share *fakeShare
}

func (f *fakeFile) Close() error { return nil }
func (f *fakeFile) Stat() (entry, error) {
	size := int64(len(f.share.data))
	if f.Reader.Len() == 0 {
		size += f.share.grown
	}
	return entry{Size: size, Modified: written}, nil
}

func client(shares ...*fakeShare) (*Client, *int) {
	dials := 0
	return &Client{
		Login: func(context.Context, string) (Login, error) { return Login{User: "reader"}, nil },
		connect: func(context.Context, string, string, Login) (share, error) {
			dials++
			return shares[min(dials, len(shares))-1], nil
		},
	}, &dials
}

func TestListsAFolderWithoutWindowsOwnFiles(t *testing.T) {
	source, dials := client(&fakeShare{items: map[string][]entry{"models": {
		{Name: "part.stl", Size: 4, Modified: written}, {Name: ".hidden", Size: 1, Modified: written},
		{Name: "Thumbs.db", Size: 1}, {Name: "Desktop.ini", Size: 1}, {Name: "pagefile.sys", Size: 1, System: true},
		{Name: "with icon", Folder: true, System: true}, {Name: "elsewhere", Link: true}, {Name: "$RECYCLE.BIN", Folder: true},
	}}})
	ctx := context.Background()
	root, err := source.Metadata(ctx, `\\tower\media\models`, "")
	if err != nil || root.Name != "models" || root.MIME != drive.FolderMIME {
		t.Fatal(root, err)
	}
	files, err := source.Children(ctx, root.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, file := range files {
		got = append(got, file.Name+" "+file.MIME[strings.LastIndexAny(file.MIME, "./")+1:])
	}
	if want := "part.stl octet-stream, .hidden octet-stream, with icon folder, elsewhere link"; strings.Join(got, ", ") != want {
		t.Fatal(got)
	}
	if size, _ := files[0].ByteSize(); files[0].ID != `\\tower\media\models\part.stl` || *size != 4 || !files[0].ModifiedAt().Equal(written) {
		t.Fatal(files[0])
	}
	if *dials != 1 {
		t.Fatal("connected more than once: ", *dials)
	}
}

func TestAFileThatChangesIsRefused(t *testing.T) {
	ctx := context.Background()
	wanted := drive.File{ID: `\\tower\media\part.stl`, Size: "4", Modified: written.Format(time.RFC3339Nano)}
	for name, test := range map[string]struct {
		share fakeShare
		ok    bool
	}{
		"same":              {fakeShare{data: "mesh"}, true},
		"changed before":    {fakeShare{data: "longer"}, false},
		"grew while copied": {fakeShare{data: "mesh", grown: 3}, false},
	} {
		source, _ := client(&test.share)
		body, err := source.Open(ctx, wanted)
		if err == nil {
			_, err = io.ReadAll(body)
			body.Close()
		}
		if (err == nil) != test.ok || (!test.ok && !errors.Is(err, errChanged)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestALostConnectionIsReplacedOnce(t *testing.T) {
	ctx := context.Background()
	first, second := &fakeShare{items: map[string][]entry{".": {}}}, &fakeShare{items: map[string][]entry{".": {}}}
	source, dials := client(first, second)
	if _, err := source.Metadata(ctx, `\\tower\media`, ""); err != nil {
		t.Fatal(err)
	}
	first.lost = true
	if _, err := source.Children(ctx, `\\tower\media`, ""); err != nil || *dials != 2 || first.closed != 1 {
		t.Fatal(err, *dials, first.closed)
	}
	second.lost = true
	if _, err := source.Children(ctx, `\\tower\media`, ""); err == nil || *dials != 3 {
		t.Fatal("a dead server was tried again and again: ", err, *dials)
	}
	source.Close()
}

func TestARefusedLoginIsReported(t *testing.T) {
	refused := ""
	source := &Client{
		Login:   func(context.Context, string) (Login, error) { return Login{}, nil },
		Refused: func(_ context.Context, server string) { refused = server },
		connect: func(context.Context, string, string, Login) (share, error) {
			return nil, &drive.Error{Code: "needs_login", Message: "no"}
		},
	}
	if _, err := source.Metadata(context.Background(), `\\tower\media`, ""); err == nil || refused != "tower" {
		t.Fatal(err, refused)
	}
}
