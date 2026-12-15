package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func testAgent(t *testing.T, e *Engine, jobID string, name string) (auth.Principal, string) {
	t.Helper()
	view, token, err := e.Auth.Create(context.Background(), name, []string{"jobs:read", "jobs:propose", "jobs:run", "proposals:read", "runs:read"}, []string{jobID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.Auth.Authenticate(context.Background(), "Bearer "+token)
	if err != nil {
		t.Fatal(err)
	}
	return p, view.ID
}
func TestDisabledJobRefusesAgentButOwnerCanRunExplicitly(t *testing.T) {
	e, owner, job, _ := setupRun(t, true)
	ctx := context.Background()
	draft := job.JobDraft
	draft.Enabled = false
	job, err := e.SaveJob(ctx, owner, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := testAgent(t, e, job.ID, "Agent")
	if _, err = e.Preview(ctx, agent, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "disabled-agent-preview"}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent previewed disabled job", err)
	}
	if _, err = e.RunJob(ctx, agent, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "disabled-agent-run"}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent ran disabled job", err)
	}
	proposal, err := e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "disabled-owner-preview"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.DecideProposal(ctx, owner, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err = e.ApplyProposal(ctx, agent, proposal.ID); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent applied disabled job", err)
	}
	if _, err = e.ApplyProposal(ctx, owner, proposal.ID); err != nil {
		t.Fatal("owner explicit run refused", err)
	}
}
func TestAgentCancelsOnlyOwnRunsAndRevokedQueuedRunNeverOpensSource(t *testing.T) {
	e, owner, job, source := setupRun(t, true)
	ctx := context.Background()
	agent, credentialID := testAgent(t, e, job.ID, "Agent")
	ownerRun, err := e.RunJob(ctx, owner, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "owner-run-cancel-scope"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.CancelRun(ctx, agent, ownerRun.ID); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent cancelled owner run", err)
	}
	if _, err = e.CancelRun(ctx, owner, ownerRun.ID); err != nil {
		t.Fatal(err)
	}
	agentRun, err := e.RunJob(ctx, agent, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "agent-own-cancel"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.CancelRun(ctx, agent, agentRun.ID); err != nil {
		t.Fatal("agent could not cancel own run", err)
	}
	agentRun, err = e.RunJob(ctx, agent, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "agent-revoked-queue"})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.RevokeCredential(ctx, owner, credentialID); err != nil {
		t.Fatal(err)
	}
	e.execute(ctx, agentRun.ID)
	result, err := e.GetRun(ctx, owner, agentRun.ID, 0, 50)
	if err != nil || result.State != "failed" || source.opens != 0 {
		t.Fatalf("revoked queued run executed: %+v opens=%d %v", result, source.opens, err)
	}
}
func TestCredentialRequiresExplicitJobScopeAndScopedConfigHasNoRoots(t *testing.T) {
	e, owner, job, _ := setupRun(t, true)
	ctx := context.Background()
	draft := CredentialDraft{Name: "Scoped", Scopes: []string{"jobs:read"}}
	if _, err := e.CreateCredential(ctx, owner, draft); err == nil {
		t.Fatal("omitted job IDs silently granted all jobs")
	}
	draft.AllJobs = true
	draft.JobIDs = []string{job.ID}
	if _, err := e.CreateCredential(ctx, owner, draft); err == nil {
		t.Fatal("ambiguous all/selected jobs accepted")
	}
	draft.JobIDs = nil
	if _, err := e.CreateCredential(ctx, owner, draft); err != nil {
		t.Fatal("explicit all jobs refused", err)
	}
	agent, _ := testAgent(t, e, job.ID, "Reader")
	config, err := e.Config(ctx, agent)
	if err != nil || len(config.Roots) != 0 {
		t.Fatalf("roots leaked: %+v %v", config.Roots, err)
	}
}
func TestOverrideItemMetadataWaitsForOwnerApproval(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	agent, _ := testAgent(t, e, job.ID, "Agent")
	source := "https://drive.google.com/drive/folders/another123?resourcekey=private-key"
	proposal, err := e.Preview(ctx, agent, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "override-private-preview", SourceURL: &source})
	if err != nil {
		t.Fatal(err)
	}
	if len(proposal.Preview.Actions.Items) != 0 {
		t.Fatal("override filenames leaked before approval")
	}
	if _, err = e.PreviewActions(ctx, agent, proposal.ID, 0, 50); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("override actions accessible before approval", err)
	}
	ownerActions, err := e.PreviewActions(ctx, owner, proposal.ID, 0, 50)
	if err != nil || len(ownerActions.Items) != 1 {
		t.Fatal("owner cannot inspect exact preview", err)
	}
	if _, err = e.DecideProposal(ctx, owner, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	actions, err := e.PreviewActions(ctx, agent, proposal.ID, 0, 50)
	if err != nil || len(actions.Items) != 1 {
		t.Fatal("approved actions unavailable", err)
	}
}
func TestPreviewFairnessReservesOwnerCapacity(t *testing.T) {
	e, owner, job, _ := setupRun(t, true)
	ctx := context.Background()
	agent, _ := testAgent(t, e, job.ID, "Agent")
	for i := 0; i < 3; i++ {
		if _, err := e.Preview(ctx, agent, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: fmt.Sprintf("agent-capacity-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Preview(ctx, agent, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "agent-capacity-four"}); err == nil {
		t.Fatal("agent filled owner reserve")
	}
	for i := 0; i < 8; i++ { // At ten outstanding, owner replaces oldest unapproved agent plan.
		if _, err := e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: fmt.Sprintf("owner-capacity-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "proposal", JobID: job.ID, State: "pending", Limit: 50})
	if err != nil || rows.Total != 10 {
		t.Fatalf("pending bound: %+v %v", rows, err)
	}
	finish, err := e.beginPreview("one", agent)
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	if release, err := e.beginPreview("two", agent); err == nil {
		release()
		t.Fatal("agent occupied both provider slots")
	}
	release, err := e.beginPreview("owner", owner)
	if err != nil {
		t.Fatal("owner slot unavailable", err)
	}
	release()
}

func TestScheduledApprovalCannotLaunderAgentAndOwnerCanApplyWhilePaused(t *testing.T) {
	e, owner, job, anchor := scheduledJob(t, false)
	ctx := context.Background()
	if err := e.scheduleTick(ctx, anchor.Add(61*time.Second)); err != nil {
		t.Fatal(err)
	}
	proposals, err := e.ListProposals(ctx, owner, job.ID, "pending", 0, 50)
	if err != nil || len(proposals.Items) != 1 {
		t.Fatal("scheduled proposal missing", err)
	}
	proposal := proposals.Items[0]
	if time.Until(proposal.ExpiresAt) < 6*24*time.Hour {
		t.Fatal("scheduled review expires before owner can return")
	}
	if _, err = e.DecideProposal(ctx, owner, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	agent, _ := testAgent(t, e, job.ID, "Agent")
	if _, err = e.ApplyProposal(ctx, agent, proposal.ID); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent applied using scheduler authority", err)
	}
	paused := true
	if _, err = e.PatchConfig(ctx, owner, ConfigPatch{SchedulesPaused: &paused}); err != nil {
		t.Fatal(err)
	}
	run, err := e.ApplyProposal(ctx, owner, proposal.ID)
	if err != nil || run.Trigger != "manual" {
		t.Fatal("owner apply while paused failed", err)
	}
	row, _ := e.State.Get(ctx, "run", run.ID)
	saved, _ := store.Decode[runRecord](row)
	if saved.Principal.Role != "admin" || time.Until(saved.AuthorizationExpiresAt) > 31*time.Minute {
		t.Fatal("owner attribution or queue expiry wrong")
	}
}
func TestScheduledProviderSlotIsIndependentOfAgentAndOwnerSlots(t *testing.T) {
	e, owner, job, _ := setupRun(t, true)
	agent, _ := testAgent(t, e, job.ID, "Agent")
	a, err := e.beginPreview("agent", agent)
	if err != nil {
		t.Fatal(err)
	}
	defer a()
	o, err := e.beginPreview("owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	defer o()
	s, err := e.beginPreview("scheduled", e.Auth.Scheduler(job.ID))
	if err != nil {
		t.Fatal("scheduler capacity was consumed", err)
	}
	defer s()
	// The owner is never told to wait for other jobs, only for the same one.
	for i := range 5 {
		release, err := e.beginPreview(fmt.Sprintf("another-%d", i), owner)
		if err != nil {
			t.Fatal("the owner's previews are limited", err)
		}
		defer release()
	}
	for name, p := range map[string]auth.Principal{"owner": owner, "second-agent": agent, "second-schedule": e.Auth.Scheduler(job.ID)} {
		if release, err := e.beginPreview(name, p); err == nil {
			release()
			t.Errorf("%s: preview started twice", name)
		} else if !retryPreviewLater(err) {
			t.Errorf("%s: capacity counted as provider failure", name)
		}
	}
}
