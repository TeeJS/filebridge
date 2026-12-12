package drive

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/model"
)

type fixtureEntry struct {
	ID, Name, MimeType, ShortcutTarget string
	Content                            *string
	Folder, NoMD5                      bool
	MtimeOffsetMS                      int64
}
type expectedCopy struct{ Rel, DriveID, Reason string }
type expectedNote struct{ Path, Kind string }
type expectedConflict struct {
	Path string
	IDs  []string
}
type expectedPlan struct {
	Copies                             []expectedCopy
	Unchanged, Filtered                int
	Skips, Errors                      []expectedNote
	Conflicts                          []expectedConflict
	PlanError, RootName, DestSubfolder string
	FoldersNotListed                   []string
}
type fixture struct {
	ID, Name string
	Job      json.RawMessage
	Drive    struct {
		Folders   map[string][]fixtureEntry
		Meta      map[string]fixtureEntry
		Transient []struct {
			Call, Folder, Body string
			Status, Times      int
		}
	}
	Dest []struct {
		Rel, Content  string
		MtimeOffsetMS int64
	}
	Expected   expectedPlan
	ExpectedV3 *expectedPlan
}

func TestPilotFixturesAgainstHTTPProvider(t *testing.T) {
	data, err := os.ReadFile("../../testdata/drive/plan-pilot.json")
	if err != nil {
		t.Fatal(err)
	}
	var suite struct {
		BaseTime time.Time
		Fixtures []fixture
	}
	if err = json.Unmarshal(data, &suite); err != nil {
		t.Fatal(err)
	}
	for _, f := range suite.Fixtures {
		t.Run(f.ID, func(t *testing.T) {
			expected := f.Expected
			if f.ExpectedV3 != nil {
				expected = *f.ExpectedV3
			}
			metadata := map[string]File{"root": {ID: "root", Name: "Root", MIME: FolderMIME}}
			contents := map[string]string{}
			makeFile := func(entry fixtureEntry) File {
				v := File{ID: entry.ID, Name: entry.Name, MIME: entry.MimeType, Modified: suite.BaseTime.Add(time.Duration(entry.MtimeOffsetMS) * time.Millisecond).Format(time.RFC3339Nano)}
				if entry.Folder {
					v.MIME = FolderMIME
				}
				if v.MIME == "" {
					v.MIME = "application/octet-stream"
				}
				v.Shortcut.TargetID = entry.ShortcutTarget
				if entry.Content != nil {
					v.Size = strconv.Itoa(len(*entry.Content))
					contents[v.ID] = *entry.Content
					if !entry.NoMD5 {
						sum := md5.Sum([]byte(*entry.Content))
						v.MD5 = hex.EncodeToString(sum[:])
					}
				}
				return v
			}
			for _, entries := range f.Drive.Folders {
				for _, entry := range entries {
					metadata[entry.ID] = makeFile(entry)
				}
			}
			for id, entry := range f.Drive.Meta {
				entry.ID = id
				metadata[id] = makeFile(entry)
			}
			listed := map[string]bool{}
			downloads, tokenCalls := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("missing bearer")
					w.WriteHeader(401)
					return
				}
				if r.URL.Query().Get("supportsAllDrives") != "true" {
					t.Error("missing shared Drive flag")
				}
				w.Header().Set("Content-Type", "application/json")
				id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
				if id != r.URL.Path {
					if r.URL.Query().Get("alt") == "media" {
						downloads++
						io.WriteString(w, contents[id])
						return
					}
					value, ok := metadata[id]
					if !ok {
						w.WriteHeader(404)
						return
					}
					json.NewEncoder(w).Encode(value)
					return
				}
				query := r.URL.Query().Get("q")
				parts := strings.Split(query, "'")
				if len(parts) < 3 {
					t.Error("invalid parent query")
					w.WriteHeader(400)
					return
				}
				parent := parts[1]
				listed[parent] = true
				for i := range f.Drive.Transient {
					failure := &f.Drive.Transient[i]
					if failure.Call == "list" && failure.Folder == parent && failure.Times > 0 {
						failure.Times--
						w.WriteHeader(failure.Status)
						io.WriteString(w, failure.Body)
						return
					}
				}
				entries, ok := f.Drive.Folders[parent]
				if !ok {
					w.WriteHeader(403)
					return
				}
				start, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
				end := start + 2
				if end > len(entries) {
					end = len(entries)
				}
				files := []File{}
				for _, entry := range entries[start:end] {
					files = append(files, makeFile(entry))
				}
				next := ""
				if end < len(entries) {
					next = strconv.Itoa(end)
				}
				json.NewEncoder(w).Encode(map[string]any{"files": files, "nextPageToken": next})
			}))
			defer server.Close()
			client := &Client{HTTP: server.Client(), Token: func(context.Context) (string, error) { tokenCalls++; return "fixture-token", nil }, BaseURL: server.URL + "/drive/v3/files", Sleep: func(context.Context, time.Duration) error { return nil }}
			job := model.JobDraft{RelativeDestination: "target", Compare: model.Compare{Mode: "changed", Time: true, Size: true}, Schedule: model.Schedule{TimeZone: "UTC"}}
			if err = json.Unmarshal(f.Job, &job); err != nil {
				t.Fatal(err)
			}
			var raw map[string]json.RawMessage
			json.Unmarshal(f.Job, &raw)
			if value, ok := raw["compare"]; ok {
				job.Compare = model.Compare{}
				json.Unmarshal(value, &job.Compare)
			}
			folderID := "root"
			if value, ok := raw["folderId"]; ok {
				json.Unmarshal(value, &folderID)
			}
			directory := t.TempDir()
			destination := "target"
			if job.SubfolderFromSource {
				destination = path.Join(destination, f.Expected.DestSubfolder)
			}
			for _, file := range f.Dest {
				target := filepath.Join(directory, filepath.FromSlash(path.Join(destination, file.Rel)))
				if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(target, []byte(file.Content), 0600); err != nil {
					t.Fatal(err)
				}
				stamp := suite.BaseTime.Add(time.Duration(file.MtimeOffsetMS) * time.Millisecond)
				if err = os.Chtimes(target, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			root, err := os.OpenRoot(directory)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			plan, err := PlanDrive(context.Background(), client, root, job, folderID, "", suite.BaseTime)
			if expected.PlanError != "" {
				if err == nil || !strings.Contains(err.Error(), "file, not a folder") {
					t.Fatalf("expected root refusal; got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := expectedPlan{Copies: []expectedCopy{}, Unchanged: plan.Unchanged, Filtered: plan.Filtered, Skips: []expectedNote{}, Errors: []expectedNote{}, Conflicts: []expectedConflict{}}
			for _, copy := range plan.Copies {
				relative := strings.TrimPrefix(copy.RelativePath, plan.Destination+"/")
				got.Copies = append(got.Copies, expectedCopy{Rel: relative, DriveID: copy.File.ID, Reason: copy.Reason})
			}
			for _, note := range plan.Skips {
				got.Skips = append(got.Skips, expectedNote{Path: note.Path, Kind: note.Code})
			}
			for _, note := range plan.Errors {
				if note.Code == "conflict" {
					got.Conflicts = append(got.Conflicts, expectedConflict{Path: note.Path, IDs: note.IDs})
				} else {
					got.Errors = append(got.Errors, expectedNote{Path: note.Path, Kind: note.Code})
				}
			}
			normalize := func(v *expectedPlan) {
				if v.Copies == nil {
					v.Copies = []expectedCopy{}
				}
				if v.Skips == nil {
					v.Skips = []expectedNote{}
				}
				if v.Errors == nil {
					v.Errors = []expectedNote{}
				}
				if v.Conflicts == nil {
					v.Conflicts = []expectedConflict{}
				}
				v.RootName = ""
				v.DestSubfolder = ""
				v.FoldersNotListed = nil
				sort.Slice(v.Copies, func(i, j int) bool { return v.Copies[i].Rel < v.Copies[j].Rel })
				sort.Slice(v.Skips, func(i, j int) bool { return v.Skips[i].Path < v.Skips[j].Path })
				sort.Slice(v.Errors, func(i, j int) bool { return v.Errors[i].Path < v.Errors[j].Path })
				sort.Slice(v.Conflicts, func(i, j int) bool { return v.Conflicts[i].Path < v.Conflicts[j].Path })
			}
			normalize(&got)
			normalize(&expected)
			if !reflect.DeepEqual(got, expected) {
				a, _ := json.MarshalIndent(got, "", " ")
				b, _ := json.MarshalIndent(expected, "", " ")
				t.Fatalf("got %s\nwant %s", a, b)
			}
			if f.Expected.RootName != "" && plan.RootName != f.Expected.RootName {
				t.Fatalf("root name %q", plan.RootName)
			}
			if f.Expected.DestSubfolder != "" && path.Base(plan.Destination) != f.Expected.DestSubfolder {
				t.Fatalf("destination %q", plan.Destination)
			}
			for _, folder := range f.Expected.FoldersNotListed {
				if listed[folder] {
					t.Fatalf("listed excluded folder %s", folder)
				}
			}
			if downloads != 0 {
				t.Fatal("planner downloaded content")
			}
			if tokenCalls < 1 {
				t.Fatal("provider did not request credentials")
			}
		})
	}
}

func TestUnicodeAndExistingCaseConflicts(t *testing.T) {
	if Fold("Straße") != Fold("STRASSE") || Fold("e\u0301") != Fold("é") {
		t.Fatal("portable Unicode collision fold missing")
	}
	directory := t.TempDir()
	os.WriteFile(filepath.Join(directory, "Existing.stl"), []byte("old"), 0600)
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = checkExistingName(root, "existing.stl"); err == nil {
		t.Fatal("case variant allowed")
	}
	if err = checkExistingName(root, "Existing.stl"); err != nil {
		t.Fatal(err)
	}
}

func TestCancelledRetryAndRepeatedPageAreBounded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Query().Get("q") != "" {
			io.WriteString(w, `{"files":[],"nextPageToken":"same"}`)
			return
		}
		w.WriteHeader(429)
		cancel()
	}))
	defer server.Close()
	client := &Client{HTTP: server.Client(), Token: func(context.Context) (string, error) { return "fixture", nil }, BaseURL: server.URL}
	if _, err := client.Metadata(ctx, "root", ""); err == nil || ctx.Err() == nil {
		t.Fatalf("cancelled retry: %v", err)
	}
	requests = 0
	if _, err := client.Children(context.Background(), "root", ""); err == nil || requests != 2 {
		t.Fatalf("unbounded/repeated pagination: %d %v", requests, err)
	}
}

func ExamplePlan_Summary() {
	p := Plan{Copies: make([]Copy, 2), Unchanged: 3}
	fmt.Println(p.Summary()) // Output: 2 files to download, 3 unchanged, 0 conflicts/errors
}
