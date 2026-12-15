package engine

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

type fakeSource struct {
	file    drive.File
	content string
	open    func(context.Context) (io.ReadCloser, error)
	opens   int
}

func (s *fakeSource) Metadata(context.Context, string, string) (drive.File, error) {
	return drive.File{ID: "root", Name: "Monthly drop", MIME: drive.FolderMIME}, nil
}
func (s *fakeSource) Children(context.Context, string, string) ([]drive.File, error) {
	return []drive.File{s.file}, nil
}
func (s *fakeSource) Open(ctx context.Context, _ drive.File) (io.ReadCloser, error) {
	s.opens++
	if s.open != nil {
		return s.open(ctx)
	}
	return io.NopCloser(strings.NewReader(s.content)), nil
}
func newFakeSource() *fakeSource {
	sum := md5.Sum([]byte("new"))
	return &fakeSource{file: drive.File{ID: "one", Name: "model.stl", MIME: "application/octet-stream", Size: "3", MD5: hex.EncodeToString(sum[:]), Modified: "2026-12-01T12:00:00Z"}, content: "new"}
}
func setupRun(t *testing.T, autonomous bool) (*Engine, auth.Principal, model.Job, *fakeSource) {
	t.Helper()
	e, p := testEngine(t)
	source := newFakeSource()
	e.Options.DriveSource = source
	draft := draftJob()
	draft.RelativeDestination = "models"
	draft.Compare = model.Compare{Mode: "all"}
	if autonomous {
		draft.Authority = "autonomous"
	}
	job, err := e.SaveJob(context.Background(), p, "", 0, draft)
	if err != nil {
		t.Fatal(err)
	}
	return e, p, job, source
}
func waitRun(t *testing.T, e *Engine, p auth.Principal, id string) model.RunDetail {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		run, err := e.GetRun(context.Background(), p, id, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		if run.State != "queued" && run.State != "running" {
			return run
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("run did not finish")
	return model.RunDetail{}
}
func TestPreviewApprovalExactApplyAndDedup(t *testing.T) {
	e, p, job, source := setupRun(t, false)
	ctx := context.Background()
	input := model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "preview-stable-id"}
	proposal, err := e.Preview(ctx, p, job.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	root, _, _ := e.Root("pilot")
	if _, err = root.Stat("models"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview created destination: %v", err)
	}
	again, err := e.Preview(ctx, p, job.ID, input)
	if err != nil || again.ID != proposal.ID {
		t.Fatal("preview retry was not deduplicated")
	}
	otherURL := "https://drive.google.com/drive/folders/changed123"
	input.SourceURL = &otherURL
	if _, err = e.Preview(ctx, p, job.ID, input); err == nil {
		t.Fatal("different request reused ID")
	}
	if _, err = e.ApplyProposal(ctx, p, proposal.ID); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("unapproved proposal applied: %v", err)
	}
	if _, err = e.DecideProposal(ctx, p, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	run, err := e.ApplyProposal(ctx, p, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	same, err := e.ApplyProposal(ctx, p, proposal.ID)
	if err != nil || same.ID != run.ID {
		t.Fatal("apply retry created another run")
	}
	if err = e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	finished := waitRun(t, e, p, run.ID)
	if finished.State != "succeeded" || finished.Files != 1 || finished.Bytes != 3 || len(finished.Outcomes.Items) != 1 {
		t.Fatalf("bad run: %+v", finished)
	}
	bytes, err := root.ReadFile("models/model.stl")
	if err != nil || string(bytes) != "new" {
		t.Fatalf("destination: %q %v", bytes, err)
	}
	info, _ := root.Stat("models/model.stl")
	if delta := info.ModTime().Sub(source.file.ModifiedAt()); delta > 2*time.Second || delta < -2*time.Second {
		t.Fatalf("timestamp not retained: %v", info.ModTime())
	}
	same, err = e.ApplyProposal(ctx, p, proposal.ID)
	if err != nil || same.ID != run.ID || source.opens != 1 {
		t.Fatal("finished apply downloaded twice")
	}
}
func TestAgentCannotSelfApproveChangeDestinationOrRunApprovalJob(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	_, token, err := e.Auth.Create(ctx, "Subscription agent", []string{"jobs:propose", "jobs:run", "jobs:read", "proposals:read", "runs:read"}, []string{job.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := e.Auth.Authenticate(ctx, "Bearer "+token)
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := e.Preview(ctx, agent, job.ID, model.PreviewRequest{ExpectedRevision: 1, RequestID: "agent-preview-01"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(proposal.SourceURL, "example123") {
		t.Fatal("folder capability leaked")
	}
	if _, err = e.DecideProposal(ctx, agent, proposal.ID, true); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent self-approved")
	}
	if _, err = e.ApplyProposal(ctx, agent, proposal.ID); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent ran unapproved job")
	}
	if _, err = e.RunJob(ctx, agent, job.ID, RunRequest{ExpectedRevision: 1, RequestID: "agent-direct-01"}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent direct run bypassed approval")
	}
	elsewhere := "elsewhere"
	if _, err = e.Preview(ctx, agent, job.ID, model.PreviewRequest{ExpectedRevision: 1, RequestID: "agent-move-01", RelativeDestination: &elsewhere}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent widened destination")
	}
	if _, err = e.DecideProposal(ctx, owner, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err = e.ApplyProposal(ctx, agent, proposal.ID); err != nil {
		t.Fatalf("approved exact run refused: %v", err)
	}
}
func TestQueuedRevocationAndStalePreviewCannotWrite(t *testing.T) {
	e, p, job, source := setupRun(t, true)
	ctx := context.Background()
	credential, token, err := e.Auth.Create(ctx, "Autonomous agent", []string{"jobs:run"}, []string{job.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := e.Auth.Authenticate(ctx, "Bearer "+token)
	run, err := e.RunJob(ctx, agent, job.ID, RunRequest{ExpectedRevision: 1, RequestID: "revoked-queued-01"})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Auth.Revoke(ctx, credential.ID); err != nil {
		t.Fatal(err)
	}
	if err = e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	finished := waitRun(t, e, p, run.ID)
	if finished.State != "failed" || source.opens != 0 {
		t.Fatalf("revoked run executed: %+v", finished)
	}
	e.Stop()
	current, err := e.GetJob(ctx, p, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := e.Preview(ctx, p, job.ID, model.PreviewRequest{ExpectedRevision: current.Revision, RequestID: "stale-preview-01"})
	if err != nil {
		t.Fatal(err)
	}
	draft := current.JobDraft
	draft.Name = "Edited"
	if _, err = e.SaveJob(ctx, p, job.ID, current.Revision, draft); err != nil {
		t.Fatal(err)
	}
	if _, err = e.DecideProposal(ctx, p, proposal.ID, true); err == nil {
		t.Fatal("stale preview approved")
	}
}
func TestLateDestinationEditSurvivesRun(t *testing.T) {
	e, p, job, _ := setupRun(t, false)
	ctx := context.Background()
	root, _, _ := e.Root("pilot")
	root.Mkdir("models", 0700)
	root.WriteFile("models/model.stl", []byte("old"), 0600)
	proposal, err := e.Preview(ctx, p, job.ID, model.PreviewRequest{ExpectedRevision: 1, RequestID: "late-edit-preview"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.DecideProposal(ctx, p, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	root.WriteFile("models/model.stl", []byte("valuable human edit"), 0600)
	run, err := e.ApplyProposal(ctx, p, proposal.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	finished := waitRun(t, e, p, run.ID)
	value, _ := root.ReadFile("models/model.stl")
	if finished.State != "failed" || string(value) != "valuable human edit" {
		t.Fatalf("late edit was lost: %+v %q", finished, value)
	}
}
func TestCancellationInterruptsStreamingAndCleansPartial(t *testing.T) {
	e, p, job, source := setupRun(t, true)
	ctx := context.Background()
	opened := make(chan struct{})
	source.open = func(ctx context.Context) (io.ReadCloser, error) {
		reader, writer := io.Pipe()
		context.AfterFunc(ctx, func() { writer.CloseWithError(ctx.Err()) })
		close(opened)
		go func() { writer.Write([]byte("n")); <-ctx.Done(); writer.Close() }()
		return reader, nil
	}
	run, err := e.RunJob(ctx, p, job.ID, RunRequest{ExpectedRevision: 1, RequestID: "cancel-streaming-01"})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-opened:
	case <-time.After(3 * time.Second):
		t.Fatal("download did not start")
	}
	if _, err = e.CancelRun(ctx, p, run.ID); err != nil {
		t.Fatal(err)
	}
	finished := waitRun(t, e, p, run.ID)
	if finished.State != "cancelled" || finished.Files != 0 {
		t.Fatalf("bad cancellation: %+v", finished)
	}
	entries, _ := os.ReadDir(filepath.Join(e.roots["pilot"].view.Path, "models"))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".filebridge3-") {
			t.Fatal("partial download survived cancellation")
		}
	}
}

type progressSource struct {
	*fakeSource
	second  drive.File
	blocked chan struct{}
}

func (s *progressSource) Children(context.Context, string, string) ([]drive.File, error) {
	return []drive.File{s.file, s.second}, nil
}

func (s *progressSource) Open(ctx context.Context, file drive.File) (io.ReadCloser, error) {
	if file.ID != s.second.ID {
		return s.fakeSource.Open(ctx, file)
	}
	close(s.blocked)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestProgressNamesCurrentFileBeforeSourceOpensAndCountsOnlyPublishedBytes(t *testing.T) {
	e, p, job, first := setupRun(t, true)
	source := &progressSource{
		fakeSource: first,
		second:     drive.File{ID: "two", Name: "next.stl", MIME: "application/octet-stream", Size: "3"},
		blocked:    make(chan struct{}),
	}
	e.Options.DriveSource = source
	ctx := context.Background()
	run, err := e.RunJob(ctx, p, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "current-file-progress"})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-source.blocked:
	case <-time.After(3 * time.Second):
		t.Fatal("second source did not open")
	}
	active, err := e.GetRun(ctx, p, run.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	progress := active.Progress
	if active.State != "running" || progress == nil || progress.RelativePath != "models/next.stl" || progress.Phase != "downloading" {
		t.Fatalf("current file was not announced before the blocked open: %+v", active)
	}
	if progress.FilesDone != 1 || progress.BytesDone != 3 || progress.FilesTotal == nil || *progress.FilesTotal != 2 || progress.BytesTotal == nil || *progress.BytesTotal != 6 {
		t.Fatalf("unpublished bytes changed progress: %+v", progress)
	}
	if active.Files != 1 || active.Bytes != 3 || len(active.Outcomes.Items) != 1 || active.Outcomes.Items[0].RelativePath != "models/model.stl" {
		t.Fatalf("unfinished file appeared as completed: %+v", active)
	}
	root, _, _ := e.Root("pilot")
	if _, err = root.Stat("models/next.stl"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("blocked source published a destination: %v", err)
	}
	if _, err = e.CancelRun(ctx, p, run.ID); err != nil {
		t.Fatal(err)
	}
	finished := waitRun(t, e, p, run.ID)
	if finished.State != "cancelled" || finished.Files != 1 || finished.Bytes != 3 || len(finished.Outcomes.Items) != 1 {
		t.Fatalf("cancellation changed verified results: %+v", finished)
	}
	value, err := root.ReadFile("models/model.stl")
	if err != nil || string(value) != first.content {
		t.Fatalf("cancellation lost the completed file: %q %v", value, err)
	}
}

func TestStartupReconcilesCommittedFileWithoutReDownload(t *testing.T) {
	e, p, job, source := setupRun(t, true)
	ctx := context.Background()
	run, err := e.RunJob(ctx, p, job.ID, RunRequest{ExpectedRevision: 1, RequestID: "restart-boundary-01"})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "run", run.ID)
		if err != nil {
			return err
		}
		value, err := store.Decode[runRecord](r)
		if err != nil {
			return err
		}
		value.View.State = "running"
		next, _ := store.Encode("run", run.ID, value)
		next.JobID = r.JobID
		next.State = "running"
		_, err = tx.Put(ctx, next, r.Version)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, writer, _ := e.Root("pilot")
	size := int64(3)
	if _, err = writer.Write(ctx, transfer.Spec{RunID: run.ID, RootID: "pilot", RelativePath: "models/model.stl", ExpectedBytes: &size, ExpectedMD5: source.file.MD5, ModifiedAt: source.file.ModifiedAt(), RootBinding: writer.RootBinding}, strings.NewReader("new")); err != nil {
		t.Fatal(err)
	}
	if err = e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	finished := waitRun(t, e, p, run.ID)
	if finished.State != "interrupted" || finished.Files != 1 || len(finished.Outcomes.Items) != 1 || source.opens != 0 {
		t.Fatalf("recovery did not reconcile: %+v", finished)
	}
	e.Stop()
	if err = e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	again, err := e.GetRun(ctx, p, run.ID, 0, 50)
	if err != nil || again.Files != 1 || again.Outcomes.Total != 1 {
		t.Fatal("recovery double-counted committed bytes")
	}
}
func TestEmptyServiceContractUsesArraysAndProviderEnums(t *testing.T) {
	e, p := testEngine(t)
	ctx := context.Background()
	inbox, err := e.Inbox(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	jobs, _ := e.ListJobs(ctx, p, 0, 50, "")
	proposals, _ := e.ListProposals(ctx, p, "", "", 0, 50)
	runs, _ := e.ListRuns(ctx, p, "", "", 0, 50)
	accounts, err := e.Accounts(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	config, err := e.Config(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"inbox": inbox, "jobs": jobs, "proposals": proposals, "runs": runs, "accounts": accounts, "config": config, "session": p.Session})
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]json.RawMessage
	json.Unmarshal(data, &object)
	for _, key := range []string{"inbox", "jobs", "proposals", "runs", "session"} {
		if strings.Contains(string(object[key]), "null") {
			t.Fatalf("null array in %s: %s", key, object[key])
		}
	}
	if len(config.Roots) != 1 || !config.Roots[0].Available || len(accounts) != 1 || accounts[0].Provider != "drive" {
		t.Fatalf("root/provider contract mismatch: %+v %+v", config.Roots, accounts)
	}
}

func TestApprovalJobOverrideRequiresApprovalAndPlainRunPreservesRevision(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	_, token, err := e.Auth.Create(ctx, "Agent", []string{"jobs:run", "jobs:propose", "proposals:read"}, []string{job.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := e.Auth.Authenticate(ctx, "Bearer "+token)
	changed := "https://drive.google.com/drive/folders/next_month123"
	proposal, err := e.Preview(ctx, agent, job.ID, model.PreviewRequest{ExpectedRevision: 1, RequestID: "autonomous-change-01", SourceURL: &changed})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.ApplyProposal(ctx, agent, proposal.ID); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("override bypassed approval: %v", err)
	}
	if left := time.Until(proposal.ExpiresAt); left < 6*24*time.Hour || left > 7*24*time.Hour {
		t.Fatalf("the owner has %s to approve an agent's link update, want seven days", left)
	}
	decided, err := e.DecideProposal(ctx, owner, proposal.ID, true)
	if err != nil || decided.DecidedBy != "Owner" || decided.DecidedAt == nil {
		t.Fatalf("approval audit missing: %+v %v", decided, err)
	}
	ordinary, err := e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: 1, RequestID: "ordinary-unchanged-01"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.DecideProposal(ctx, owner, ordinary.ID, true); err != nil {
		t.Fatal(err)
	}
	run, err := e.ApplyProposal(ctx, owner, ordinary.ID)
	if err != nil {
		t.Fatal(err)
	}
	current, err := e.GetJob(ctx, owner, job.ID)
	if err != nil || current.Revision != 1 || run.Revision != 1 {
		t.Fatal("run invalidated an unchanged job editor")
	}
	planBefore, err := e.State.Get(ctx, planKind, ordinary.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.recordOutcome(ctx, run.ID, model.FileOutcome{RelativePath: "models/model.stl", State: "downloaded", Bytes: 3, SHA256: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if err = e.recordOutcome(ctx, run.ID, model.FileOutcome{RelativePath: "models/model.stl", State: "downloaded", Bytes: 3, SHA256: "fixture"}); err != nil {
		t.Fatal(err)
	}
	row, _ := e.State.Get(ctx, "run", run.ID)
	saved, _ := store.Decode[runRecord](row)
	planAfter, _ := e.State.Get(ctx, planKind, ordinary.ID)
	if saved.View.Files != 1 || saved.View.Bytes != 3 || len(row.Payload) > 16384 || planAfter.Version != planBefore.Version {
		t.Fatal("file bookkeeping duplicated totals or rewrote the immutable plan")
	}
}
