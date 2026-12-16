package browserworker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fields = map[string]any

const (
	alpha      = "/posts/alpha"
	beta       = "/posts/beta"
	stagedPath = testTask + "/i0001-f001"
)

var goodHash = strings.Repeat("ab", 32)

func crawlTask() Task {
	return Task{
		Protocol: Protocol,
		TaskID:   testTask,
		Kind:     KindCrawl,
		Profile:  "mystery-makers",
		StartURL: "https://example.com/library",
		MaxItems: 4,
		RunDate:  "2026-12-12",
		Limits:   Limits{DownloadStartMs: 30000, ItemMaxMs: 600000, MaxFileBytes: 1 << 20, ItemDelayMs: 0},
	}
}

func previewTask() Task {
	task := crawlTask()
	task.Kind = KindPreview
	return task
}

// line builds one event; taskId defaults to the test task.
func line(values fields) string {
	if _, ok := values["taskId"]; !ok {
		values["taskId"] = testTask
	}
	data, err := json.Marshal(values)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func phase(name string) string { return line(fields{"type": "phase", "phase": name}) }
func itemStart(id string) string {
	return line(fields{"type": "item-start", "itemId": id, "name": "Alpha", "relativeFolder": "Mystery Makers/2026-03", "issueDate": "2026-03-01"})
}
func previewItem(id string) string {
	return line(fields{"type": "item", "itemId": id, "name": "Alpha", "relativeFolder": "Mystery Makers/2026-03"})
}
func fileStaged(id, name, path string) string {
	return line(fields{"type": "file-staged", "itemId": id, "filename": name, "relativeStagedPath": path, "bytes": 3, "sha256": goodHash, "finalUrlHost": "cdn.example.com"})
}
func itemDone(id string, files ...string) string {
	return line(fields{"type": "item-done", "itemId": id, "ok": true, "files": files})
}
func itemFailed(id, kind string) string {
	return line(fields{"type": "item-done", "itemId": id, "ok": false, "errorKind": kind, "error": "It failed."})
}
func endOK() string { return line(fields{"type": "end", "ok": true, "stopped": false}) }
func endStopped(kind string) string {
	return line(fields{"type": "end", "ok": false, "stopped": true, "errorKind": kind})
}

// streamHandler answers POST /v1/tasks with the given lines, then runs after.
func streamHandler(lines []string, after func(w http.ResponseWriter, r *http.Request)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tasks" {
			reply(w, 404, `{"error":{"code":"not_found","message":"Not found."}}`)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		for _, text := range lines {
			_, _ = io.WriteString(w, text+"\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
		if after != nil {
			after(w, r)
		}
	})
}

func runScript(t *testing.T, task Task, lines ...string) ([]Event, Event, error) {
	t.Helper()
	client := newTestClient(t, streamHandler(lines, nil), nil)
	var got []Event
	end, err := client.RunTask(context.Background(), task, func(event Event) error {
		got = append(got, event)
		return nil
	})
	return got, end, err
}

func types(events []Event) string {
	names := make([]string, 0, len(events))
	for _, event := range events {
		names = append(names, event.Type)
	}
	return strings.Join(names, ",")
}

func TestRunTaskCrawlHappyPath(t *testing.T) {
	second := testTask + "/i0001-f002"
	got, end, err := runScript(t, crawlTask(),
		phase("starting"),
		itemStart(alpha),
		"",
		line(fields{"type": "phase", "phase": "downloading", "itemId": alpha}),
		fileStaged(alpha, "parts.zip", stagedPath),
		"   ",
		fileStaged(alpha, "notes.pdf", second),
		line(fields{"type": "blocked-request", "finalUrlHost": "tracker.example.net"}),
		itemDone(alpha, "parts.zip", "notes.pdf"),
		itemStart(beta),
		itemFailed(beta, "timeout"),
		endOK(),
	)
	if err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if want := "phase,item-start,phase,file-staged,file-staged,blocked-request,item-done,item-start,item-done,end"; types(got) != want {
		t.Fatalf("events\n got %s\nwant %s", types(got), want)
	}
	if !end.OK || end.Stopped || end.Type != EventEnd {
		t.Fatalf("unexpected end: %+v", end)
	}
	staged := got[3]
	if staged.RelativeStagedPath != stagedPath || staged.Bytes != 3 || staged.SHA256 != goodHash || staged.Filename != "parts.zip" || staged.FinalURLHost != "cdn.example.com" {
		t.Fatalf("unexpected staged file: %+v", staged)
	}
	if got[1].IssueDate != "2026-03-01" || got[1].RelativeFolder != "Mystery Makers/2026-03" {
		t.Fatalf("unexpected item start: %+v", got[1])
	}
}

func TestRunTaskPreviewHappyPath(t *testing.T) {
	task := previewTask()
	task.ItemIDs = []string{alpha, beta}
	got, end, err := runScript(t, task,
		phase("listing"),
		itemFailed(beta, "item-unavailable"),
		previewItem(alpha),
		endOK(),
	)
	if err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if types(got) != "phase,item-done,item,end" || !end.OK {
		t.Fatalf("unexpected events %s, end %+v", types(got), end)
	}
}

func TestRunTaskStoppedEndIsAResultNotAnError(t *testing.T) {
	for _, kind := range []string{EndNeedsLogin, EndCancelled, EndProfileBusy, "repeated-failures"} {
		lines := []string{phase("checking sign-in")}
		switch kind {
		case EndNeedsLogin:
			lines = append(lines, line(fields{"type": "needs-login", "errorKind": kind, "error": "Sign in again."}))
		case EndProfileBusy, "repeated-failures":
			lines = append(lines, line(fields{"type": "fatal", "errorKind": kind, "error": "Stopped."}))
		}
		lines = append(lines, endStopped(kind))
		_, end, err := runScript(t, crawlTask(), lines...)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if end.OK || !end.Stopped || end.ErrorKind != kind {
			t.Fatalf("%s: unexpected end %+v", kind, end)
		}
	}
	// Cancelled in the middle of an item: the item never finishes, and that is allowed.
	_, end, err := runScript(t, crawlTask(), itemStart(alpha), fileStaged(alpha, "parts.zip", stagedPath), endStopped(EndCancelled))
	if err != nil || end.ErrorKind != EndCancelled {
		t.Fatalf("cancel mid-item: %+v %v", end, err)
	}
}

func TestRunTaskRejectsEventsOutsideTheContract(t *testing.T) {
	otherTask := "ffffffffffffffffffffffffffffffff"
	restricted := crawlTask()
	restricted.ItemIDs = []string{alpha}
	skipping := crawlTask()
	skipping.SeenItemIDs = []string{alpha}
	one := crawlTask()
	one.MaxItems = 1
	none := crawlTask()
	none.MaxItems = 0
	staged := func(change fields) string {
		values := fields{"type": "file-staged", "itemId": alpha, "filename": "parts.zip", "relativeStagedPath": stagedPath, "bytes": 3, "sha256": goodHash}
		for key, value := range change {
			values[key] = value
		}
		return line(values)
	}
	started := func(change fields) string {
		values := fields{"type": "item-start", "itemId": alpha, "name": "Alpha", "relativeFolder": "Mystery Makers/2026-03"}
		for key, value := range change {
			values[key] = value
		}
		return line(values)
	}

	cases := []struct {
		name  string
		task  Task
		lines []string
		// seen is how many events reach the handler before the stream is refused.
		seen int
	}{
		{"event for another task", crawlTask(), []string{line(fields{"type": "phase", "phase": "x", "taskId": otherTask})}, 0},
		{"event with no task", crawlTask(), []string{`{"type":"phase","phase":"x"}`}, 0},
		{"unknown type", crawlTask(), []string{line(fields{"type": "shell", "phase": "x"})}, 0},
		{"not json", crawlTask(), []string{phase("a"), "this is not json"}, 1},
		{"json array", crawlTask(), []string{"[1,2]"}, 0},
		{"progress outside an item", crawlTask(), []string{line(fields{"type": "progress", "itemId": alpha, "file": 1, "fileCount": 1, "bytes": 3})}, 0},
		{"progress of a file that does not exist", crawlTask(), []string{itemStart(alpha), line(fields{"type": "progress", "itemId": alpha, "file": 3, "fileCount": 2, "bytes": 3})}, 1},
		{"phase without a name", crawlTask(), []string{line(fields{"type": "phase"})}, 0},
		{"oversized event", crawlTask(), []string{phase(strings.Repeat("x", 2<<20))}, 0},
		{"stream closes before end", crawlTask(), []string{phase("a"), itemStart(alpha)}, 2},
		{"truncated event", crawlTask(), []string{phase("a"), `{"type":"end","taskId":"` + testTask + `","ok":tr`}, 1},

		{"preview item during crawl", crawlTask(), []string{previewItem(alpha)}, 0},
		{"download start during preview", previewTask(), []string{itemStart(alpha)}, 0},
		{"staged file during preview", previewTask(), []string{previewItem(alpha), staged(nil)}, 1},
		{"item with no name", crawlTask(), []string{started(fields{"name": "\u0007"})}, 0},
		{"item with no identity", crawlTask(), []string{line(fields{"type": "item-start", "name": "Alpha", "relativeFolder": "A"})}, 0},
		{"identity is a full address", crawlTask(), []string{started(fields{"itemId": "https://example.com/posts/alpha"})}, 0},
		{"identity with a query", crawlTask(), []string{started(fields{"itemId": "/posts/alpha?token=1"})}, 0},
		{"identity with a control character", crawlTask(), []string{started(fields{"itemId": "/posts/al\u0000pha"})}, 0},
		{"identity too long", crawlTask(), []string{started(fields{"itemId": "/" + strings.Repeat("a", 3000)})}, 0},
		{"item not authorized", restricted, []string{itemStart(beta)}, 0},
		{"failure for an item not authorized", restricted, []string{itemFailed(beta, "item-unavailable")}, 0},
		{"item already fetched", skipping, []string{itemStart(alpha)}, 0},
		{"same item twice", crawlTask(), []string{itemStart(alpha), itemFailed(alpha, "timeout"), itemStart(alpha)}, 2},
		{"more items than the limit", one, []string{itemStart(alpha), itemFailed(alpha, "timeout"), itemStart(beta)}, 2},
		{"any item when the limit is zero", none, []string{itemStart(alpha)}, 0},
		{"second item before the first finished", crawlTask(), []string{itemStart(alpha), itemStart(beta)}, 1},
		{"folder escapes upward", crawlTask(), []string{started(fields{"relativeFolder": "../../etc"})}, 0},
		{"folder is absolute", crawlTask(), []string{started(fields{"relativeFolder": "/etc"})}, 0},
		{"folder with a backslash", crawlTask(), []string{started(fields{"relativeFolder": `a\..\b`})}, 0},
		{"folder is a device name", crawlTask(), []string{started(fields{"relativeFolder": "Site/CON"})}, 0},
		{"folder is missing", crawlTask(), []string{started(fields{"relativeFolder": ""})}, 0},
		{"issue date is not a date", crawlTask(), []string{started(fields{"issueDate": "2026-13-40"})}, 0},

		{"staged file with no item", crawlTask(), []string{staged(nil)}, 0},
		{"staged file for another item", crawlTask(), []string{itemStart(alpha), staged(fields{"itemId": beta})}, 1},
		{"staged path climbs out", crawlTask(), []string{itemStart(alpha), staged(fields{"relativeStagedPath": testTask + "/../" + otherTask + "/i0001-f001"})}, 1},
		{"staged path in another task", crawlTask(), []string{itemStart(alpha), staged(fields{"relativeStagedPath": otherTask + "/i0001-f001"})}, 1},
		{"staged path is absolute", crawlTask(), []string{itemStart(alpha), staged(fields{"relativeStagedPath": "/etc/passwd"})}, 1},
		{"staged path is the manifest", crawlTask(), []string{itemStart(alpha), staged(fields{"relativeStagedPath": testTask + "/.filebridge-task.json"})}, 1},
		{"staged path in scratch", crawlTask(), []string{itemStart(alpha), staged(fields{"relativeStagedPath": testTask + "/scratch/i0001-f001"})}, 1},
		{"staged path reported twice", crawlTask(), []string{itemStart(alpha), staged(nil), staged(fields{"filename": "other.zip"})}, 2},
		{"file name with a folder", crawlTask(), []string{itemStart(alpha), staged(fields{"filename": "a/b.zip"})}, 1},
		{"file name is dot-dot", crawlTask(), []string{itemStart(alpha), staged(fields{"filename": ".."})}, 1},
		{"file name with a colon", crawlTask(), []string{itemStart(alpha), staged(fields{"filename": "a:b.zip"})}, 1},
		{"file name is missing", crawlTask(), []string{itemStart(alpha), staged(fields{"filename": ""})}, 1},
		{"file names differ only by case", crawlTask(), []string{itemStart(alpha), staged(nil), staged(fields{"filename": "PARTS.ZIP", "relativeStagedPath": testTask + "/i0001-f002"})}, 2},
		{"file over the size limit", crawlTask(), []string{itemStart(alpha), staged(fields{"bytes": 1<<20 + 1})}, 1},
		{"negative size", crawlTask(), []string{itemStart(alpha), staged(fields{"bytes": -1})}, 1},
		{"hash too short", crawlTask(), []string{itemStart(alpha), staged(fields{"sha256": "abcd"})}, 1},
		{"hash in upper case", crawlTask(), []string{itemStart(alpha), staged(fields{"sha256": strings.ToUpper(goodHash)})}, 1},

		{"success never started", crawlTask(), []string{itemDone(alpha, "parts.zip")}, 0},
		{"success with no files", crawlTask(), []string{itemStart(alpha), itemDone(alpha)}, 1},
		{"success lists a file that was not staged", crawlTask(), []string{itemStart(alpha), staged(nil), itemDone(alpha, "parts.zip", "extra.zip")}, 2},
		{"success omits a staged file", crawlTask(), []string{itemStart(alpha), staged(nil), staged(fields{"filename": "b.zip", "relativeStagedPath": testTask + "/i0001-f002"}), itemDone(alpha, "parts.zip")}, 3},
		{"success for another item", crawlTask(), []string{itemStart(alpha), staged(nil), itemDone(beta, "parts.zip")}, 2},
		{"success with an error kind", crawlTask(), []string{itemStart(alpha), staged(nil), line(fields{"type": "item-done", "itemId": alpha, "ok": true, "files": []string{"parts.zip"}, "errorKind": "timeout"})}, 2},
		{"failure with no kind", crawlTask(), []string{itemStart(alpha), line(fields{"type": "item-done", "itemId": alpha, "ok": false})}, 1},
		{"malformed error kind", crawlTask(), []string{itemStart(alpha), itemFailed(alpha, "Bad Kind\n")}, 1},
		{"fatal with no kind", crawlTask(), []string{line(fields{"type": "fatal", "error": "x"})}, 0},

		{"end is neither finished nor stopped", crawlTask(), []string{line(fields{"type": "end", "ok": false, "stopped": false})}, 0},
		{"end is both finished and stopped", crawlTask(), []string{line(fields{"type": "end", "ok": true, "stopped": true, "errorKind": "x"})}, 0},
		{"stopped with no kind", crawlTask(), []string{line(fields{"type": "end", "ok": false, "stopped": true})}, 0},
		{"success with an item still open", crawlTask(), []string{itemStart(alpha), staged(nil), endOK()}, 2},
		{"success after a fatal error", crawlTask(), []string{line(fields{"type": "fatal", "errorKind": "fatal", "error": "x"}), endOK()}, 1},
		{"success after needs-login", crawlTask(), []string{line(fields{"type": "needs-login", "errorKind": "needs-login"}), endOK()}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := runScript(t, tc.task, tc.lines...)
			wantKind(t, err, KindProtocol)
			if len(got) != tc.seen {
				t.Fatalf("handler saw %d event(s) (%s), want %d", len(got), types(got), tc.seen)
			}
		})
	}
}

func TestRunTaskCleansDisplayTextOnly(t *testing.T) {
	got, _, err := runScript(t, crawlTask(),
		line(fields{"type": "item-start", "itemId": alpha, "name": "  Al\u001b[31mpha‮\n", "collection": "Sea\u0000son 1", "relativeFolder": "Mystery Makers/2026-03"}),
		line(fields{"type": "blocked-request", "finalUrlHost": "evil.example/<script>"}),
		line(fields{"type": "item-done", "itemId": alpha, "ok": false, "errorKind": "timeout", "error": "Too\nslow" + strings.Repeat("!", 500)}),
		endOK(),
	)
	if err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if got[0].Name != "Al[31mpha" || got[0].Collection != "Season 1" {
		t.Fatalf("display text not cleaned: %q %q", got[0].Name, got[0].Collection)
	}
	if got[1].FinalURLHost != "" {
		t.Fatalf("a malformed host was passed on: %q", got[1].FinalURLHost)
	}
	if !strings.HasPrefix(got[2].Error, "Too slow!") || len([]rune(got[2].Error)) != maxMessageRunes {
		t.Fatalf("error text not cleaned or bounded: %d runes", len([]rune(got[2].Error)))
	}
}

func TestRunTaskRefusesBadTasksBeforeSending(t *testing.T) {
	var requests atomic.Int32
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		reply(w, 500, `{}`)
	}), nil)
	change := func(edit func(*Task)) Task {
		task := crawlTask()
		edit(&task)
		return task
	}
	bad := map[string]Task{
		"protocol":        change(func(task *Task) { task.Protocol = 2 }),
		"task id":         change(func(task *Task) { task.TaskID = "../" + testTask }),
		"upper task id":   change(func(task *Task) { task.TaskID = strings.ToUpper(testTask) }),
		"kind":            change(func(task *Task) { task.Kind = "delete" }),
		"profile":         change(func(task *Task) { task.Profile = "../profiles" }),
		"negative items":  change(func(task *Task) { task.MaxItems = -1 }),
		"no size limit":   change(func(task *Task) { task.Limits.MaxFileBytes = 0 }),
		"empty item list": change(func(task *Task) { task.ItemIDs = []string{} }),
	}
	for name, task := range bad {
		_, err := client.RunTask(context.Background(), task, func(Event) error { return nil })
		if KindOf(err) != KindRequest {
			t.Errorf("%s: want a request error, got %v", name, err)
		}
	}
	_, err := client.RunTask(context.Background(), crawlTask(), nil)
	wantKind(t, err, KindRequest)
	if requests.Load() != 0 {
		t.Fatalf("%d bad task(s) reached the worker", requests.Load())
	}
}

func TestRunTaskSendsTheContractShape(t *testing.T) {
	bodies := make(chan fields, 1)
	headers := make(chan http.Header, 1)
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body fields
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies <- body
		headers <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		_, _ = io.WriteString(w, endOK()+"\n")
	}), nil)
	task := crawlTask()
	task.Rule = Rule{Protocol: 1, ID: "mystery", Name: "Mystery Makers", Hosts: []string{"example.com"}, Item: RuleItem{Prepare: []Locator{}, Download: Locator{By: "css", Selector: "a.download"}, DateSelector: "time.issued"}}
	if _, err := client.RunTask(context.Background(), task, func(Event) error { return nil }); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	body, header := <-bodies, <-headers
	if header.Get("Authorization") != "Bearer "+testToken || header.Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected headers: %v", header)
	}
	if list, ok := body["seenItemIds"].([]any); !ok || len(list) != 0 {
		t.Fatalf("seenItemIds must be an empty list, got %#v", body["seenItemIds"])
	}
	if _, present := body["itemIds"]; present {
		t.Fatalf("itemIds must be left out when the task is unrestricted")
	}
	if _, present := body["issueDate"]; present {
		t.Fatalf("issueDate must be left out when unknown")
	}
	if body["protocol"] != float64(1) || body["taskId"] != testTask || body["kind"] != "crawl" || body["maxItems"] != float64(4) || body["runDate"] != "2026-12-12" {
		t.Fatalf("unexpected task fields: %#v", body)
	}
	rule, _ := body["rule"].(fields)
	item, _ := rule["item"].(fields)
	download, _ := item["download"].(fields)
	if item["dateSelector"] != "time.issued" || download["by"] != "css" || download["selector"] != "a.download" {
		t.Fatalf("unexpected rule item: %#v", item)
	}
	if _, present := download["exact"]; present {
		t.Fatalf("an unset locator option must be left out: %#v", download)
	}
	limits, _ := body["limits"].(fields)
	if limits["maxFileBytes"] != float64(1<<20) || limits["downloadStartMs"] != float64(30000) {
		t.Fatalf("unexpected limits: %#v", limits)
	}
}

func TestRunTaskMapsRefusalsBeforeTheStream(t *testing.T) {
	cases := []struct {
		status int
		body   string
		kind   string
	}{
		{507, `{"error":{"code":"spool_full","message":"The download spool is full."}}`, KindSpoolFull},
		{409, `{"error":{"code":"task_running","message":"This task is already running."}}`, KindBusy},
		{400, `{"error":{"code":"validation","message":"The task is not valid.","issues":[{"path":"startUrl","message":"Start address refused."}]}}`, KindValidation},
		{401, `{"error":{"code":"unauthorized","message":"A valid worker token is required."}}`, KindUnauthorized},
	}
	for _, tc := range cases {
		client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reply(w, tc.status, tc.body) }), nil)
		calls := 0
		_, err := client.RunTask(context.Background(), crawlTask(), func(Event) error { calls++; return nil })
		got := wantKind(t, err, tc.kind)
		if calls != 0 || got.Status != tc.status {
			t.Fatalf("status %d: handler ran %d time(s), error status %d", tc.status, calls, got.Status)
		}
		if tc.kind == KindValidation && (len(got.Issues) != 1 || got.Issues[0].Path != "startUrl") {
			t.Fatalf("issues not carried: %+v", got.Issues)
		}
	}
	// A 200 that is not an event stream is not trusted either.
	client := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reply(w, 200, endOK()) }), nil)
	_, err := client.RunTask(context.Background(), crawlTask(), func(Event) error { return nil })
	wantKind(t, err, KindProtocol)
}

// waitForDisconnect reports whether the worker side saw the engine go away.
func waitForDisconnect(gone chan<- bool) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			gone <- true
		case <-time.After(5 * time.Second):
			gone <- false
		}
	}
}

func TestRunTaskHandlerErrorStopsAndDisconnects(t *testing.T) {
	gone := make(chan bool, 1)
	client := newTestClient(t, streamHandler([]string{phase("starting"), itemStart(alpha)}, waitForDisconnect(gone)), nil)
	stop := errors.New("ledger write failed")
	calls := 0
	_, err := client.RunTask(context.Background(), crawlTask(), func(Event) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) || KindOf(err) != "" {
		t.Fatalf("the handler's own error must come back unchanged, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times after its error", calls)
	}
	if !<-gone {
		t.Fatalf("the worker was not disconnected, so the task would keep running")
	}
}

func TestRunTaskCancellationDisconnects(t *testing.T) {
	gone := make(chan bool, 1)
	client := newTestClient(t, streamHandler([]string{phase("starting")}, waitForDisconnect(gone)), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := client.RunTask(ctx, crawlTask(), func(Event) error {
		time.AfterFunc(50*time.Millisecond, cancel)
		return nil
	})
	wantKind(t, err, KindCancelled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancellation must unwrap to context.Canceled: %v", err)
	}
	if !<-gone {
		t.Fatalf("the worker was not disconnected on cancellation")
	}

	// Cancelled while the handler runs: reported as cancelled, not as a broken stream.
	gone = make(chan bool, 1)
	client = newTestClient(t, streamHandler([]string{phase("starting")}, waitForDisconnect(gone)), nil)
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	_, err = client.RunTask(ctx, crawlTask(), func(Event) error {
		cancel()
		return nil
	})
	wantKind(t, err, KindCancelled)
	if !<-gone {
		t.Fatalf("the worker was not disconnected on cancellation inside the handler")
	}
}

func TestRunTaskSilentStreamIsAbandoned(t *testing.T) {
	gone := make(chan bool, 1)
	client := newTestClient(t, streamHandler([]string{phase("starting")}, waitForDisconnect(gone)), func(options *Options) {
		options.StreamIdle = 150 * time.Millisecond
	})
	started := time.Now()
	_, err := client.RunTask(context.Background(), crawlTask(), func(Event) error { return nil })
	wantKind(t, err, KindStalled)
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("a silent stream took %s to abandon", elapsed)
	}
	if !<-gone {
		t.Fatalf("the worker was not disconnected after the stall")
	}
}

func TestRunTaskHeartbeatsKeepTheStreamOpen(t *testing.T) {
	client := newTestClient(t, streamHandler([]string{phase("starting")}, func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		for range 8 {
			time.Sleep(100 * time.Millisecond)
			_, _ = io.WriteString(w, "\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = io.WriteString(w, endOK()+"\n")
	}), func(options *Options) {
		// Shorter than the whole stream, longer than the gap between heartbeats.
		options.StreamIdle = 500 * time.Millisecond
	})
	end, err := client.RunTask(context.Background(), crawlTask(), func(Event) error { return nil })
	if err != nil || !end.OK {
		t.Fatalf("heartbeats did not keep the stream open: %+v %v", end, err)
	}
}

func TestRunTaskIdleLimitPausesWhileTheHandlerWorks(t *testing.T) {
	client := newTestClient(t, streamHandler([]string{phase("starting"), endOK()}, nil), func(options *Options) {
		options.StreamIdle = 100 * time.Millisecond
	})
	slow := true
	_, err := client.RunTask(context.Background(), crawlTask(), func(Event) error {
		if slow {
			slow = false
			time.Sleep(400 * time.Millisecond) // for example, hashing a large staged file
		}
		return nil
	})
	if err != nil {
		t.Fatalf("a slow handler must not count as a silent worker: %v", err)
	}
}

func TestReadLine(t *testing.T) {
	// Covered through RunTask for whole streams; this pins the size bound exactly.
	client := newTestClient(t, streamHandler([]string{phase(strings.Repeat("x", maxEventBytes))}, nil), nil)
	_, err := client.RunTask(context.Background(), crawlTask(), func(Event) error { return nil })
	wantKind(t, err, KindProtocol)

	// An event just under the bound, split across many reads, still arrives whole.
	long := strings.Repeat("y", 200<<10)
	got, _, err := runScript(t, crawlTask(), line(fields{"type": "item-done", "itemId": alpha, "ok": false, "errorKind": "timeout", "error": long}), endOK())
	if err != nil || len(got) != 2 || len([]rune(got[0].Error)) != maxMessageRunes {
		t.Fatalf("a long event was not read whole: %d events, %v", len(got), err)
	}
}
