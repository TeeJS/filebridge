package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func scheduledJob(t *testing.T, autonomous bool) (*Engine, auth.Principal, model.Job, time.Time) {
	t.Helper()
	e, p, job, _ := setupRun(t, autonomous)
	draft := job.JobDraft
	draft.Schedule = model.Schedule{Kind: "interval", EveryMinutes: 1, TimeZone: "America/Denver", MissedPolicy: "once"}
	var err error
	job, err = e.SaveJob(context.Background(), p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	anchor := time.Now().UTC().Add(-61 * time.Second)
	setScheduleAnchor(t, e, job.ID, anchor)
	return e, p, job, anchor
}
func setScheduleAnchor(t *testing.T, e *Engine, id string, anchor time.Time) {
	t.Helper()
	err := e.State.Update(context.Background(), func(tx *store.Tx) error {
		r, err := tx.Get(context.Background(), "job", id)
		if err != nil {
			return err
		}
		job, err := store.Decode[jobRecord](r)
		if err != nil {
			return err
		}
		job.ScheduleAnchor, job.View.UpdatedAt = anchor, anchor
		next, err := store.Encode("job", id, job)
		if err != nil {
			return err
		}
		next.State = r.State
		_, err = tx.Put(context.Background(), next, r.Version)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestSchedulerAutonomousClaimSurvivesReplayAndManagementRotation(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	ctx := context.Background()
	now := anchor.Add(61 * time.Second)
	// Nothing happens merely by creating/configuring an engine.
	runs, _ := e.ListRuns(ctx, p, job.ID, "", 0, 50)
	if runs.Total != 0 {
		t.Fatal("schedule started by configuration")
	}
	if err := e.claimOccurrence(ctx, job.ID, now); err != nil {
		t.Fatal(err)
	}
	// Claim persistence precedes any provider work, just as at an abrupt restart.
	claims, err := e.State.Scan(ctx, store.Query{Kind: "schedule_claim", State: "pending", Limit: 10})
	if err != nil || len(claims.Items) != 1 {
		t.Fatalf("claim missing: %+v %v", claims, err)
	}
	settings, err := e.settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	options := e.Options
	options.ManagementToken = strings.Repeat("b", 64)
	state := e.State
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e, err = New(ctx, state, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	p, err = e.Auth.Authenticate(ctx, "Bearer "+strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	if err = e.scheduleTick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err = e.scheduleTick(ctx, now); err != nil {
		t.Fatal(err)
	}
	runs, err = e.ListRuns(ctx, p, job.ID, "", 0, 50)
	if err != nil || runs.Total != 1 || runs.Items[0].Trigger != "schedule" || runs.Items[0].State != "queued" {
		t.Fatalf("queue: %+v %v", runs, err)
	}
	row, _ := e.State.Get(ctx, "run", runs.Items[0].ID)
	run, _ := store.Decode[runRecord](row)
	if run.Principal.Role != "system" || run.Principal.CredentialID != "scheduler:"+job.ID {
		t.Fatal("management identity leaked into schedule")
	}
	// A second rotation after queueing also leaves internal authority valid.
	e.Auth, err = auth.New(e.State, e.InstanceID, strings.Repeat("c", 64), settings.SchedulerSecret)
	if err != nil {
		t.Fatal(err)
	}
	p, _ = e.Auth.Authenticate(ctx, "Bearer "+strings.Repeat("c", 64))
	if retry := e.execute(ctx, run.View.ID); retry {
		t.Fatal("scheduled execution failed")
	}
	finished, err := e.GetRun(ctx, p, run.View.ID, 0, 50)
	if err != nil || finished.State != "succeeded" || finished.Files != 1 {
		t.Fatalf("result: %+v %v", finished, err)
	}
}
func TestSchedulerApprovalCreatesOneInboxPreviewAndCannotSelfApprove(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, false)
	ctx := context.Background()
	now := anchor.Add(61 * time.Second)
	if err := e.scheduleTick(ctx, now); err != nil {
		t.Fatal(err)
	}
	proposals, err := e.ListProposals(ctx, p, job.ID, "pending", 0, 50)
	if err != nil || proposals.Total != 1 {
		t.Fatalf("proposal: %+v %v", proposals, err)
	}
	proposal := proposals.Items[0]
	if proposal.Proposer != "Scheduler" {
		t.Fatal("wrong proposer")
	}
	if _, err = e.ApplyProposal(ctx, e.Auth.Scheduler(job.ID), proposal.ID); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("self approved: %v", err)
	}
	if err = e.scheduleTick(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	proposals, _ = e.ListProposals(ctx, p, job.ID, "pending", 0, 50)
	if proposals.Total != 1 {
		t.Fatal("scheduler flooded pending approval")
	}
	if _, err = e.DecideProposal(ctx, p, proposal.ID, true); err != nil {
		t.Fatal(err)
	}
	run, err := e.ApplyProposal(ctx, p, proposal.ID)
	if err != nil || run.Trigger != "schedule" {
		t.Fatalf("owner apply: %+v %v", run, err)
	}
}
func TestSchedulerPauseDisabledForeignOwnerAndOverlap(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	ctx := context.Background()
	now := anchor.Add(61 * time.Second)
	paused := true
	if _, err := e.PatchConfig(ctx, p, ConfigPatch{SchedulesPaused: &paused}); err != nil {
		t.Fatal(err)
	}
	if err := e.scheduleTick(ctx, now); err != nil {
		t.Fatal(err)
	}
	claims, _ := e.State.Scan(ctx, store.Query{Kind: "schedule_claim", Limit: 100})
	if claims.Total != 0 {
		t.Fatal("claimed while paused")
	}
	paused = false
	if _, err := e.PatchConfig(ctx, p, ConfigPatch{SchedulesPaused: &paused}); err != nil {
		t.Fatal(err)
	}
	if err := e.scheduleTick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := e.scheduleTick(ctx, now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	runs, _ := e.ListRuns(ctx, p, job.ID, "", 0, 50)
	if runs.Total != 1 {
		t.Fatal("overlapping schedule queued")
	}
	if _, err := e.CancelRun(ctx, p, runs.Items[0].ID); err != nil {
		t.Fatal(err)
	}
	draft := job.JobDraft
	draft.Enabled = false
	job, err := e.SaveJob(ctx, p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.scheduleTick(ctx, now.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	runs, _ = e.ListRuns(ctx, p, job.ID, "", 0, 50)
	if runs.Total != 1 {
		t.Fatal("disabled job scheduled")
	}
	draft.Enabled = true
	job, err = e.SaveJob(ctx, p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "job", job.ID)
		if err != nil {
			return err
		}
		j, err := store.Decode[jobRecord](r)
		if err != nil {
			return err
		}
		j.OwnerID = "another-installation"
		next, err := store.Encode("job", job.ID, j)
		if err != nil {
			return err
		}
		next.State = "enabled"
		_, err = tx.Put(ctx, next, r.Version)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.scheduleTick(ctx, now.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	runs, _ = e.ListRuns(ctx, p, job.ID, "", 0, 50)
	if runs.Total != 1 {
		t.Fatal("foreign owner scheduled")
	}
}
func TestSchedulerMissedPolicyAndFailureAppearsInInbox(t *testing.T) {
	for _, policy := range []string{"once", "skip"} {
		t.Run(policy, func(t *testing.T) {
			e, p, job, anchor := scheduledJob(t, true)
			ctx := context.Background()
			if policy == "skip" {
				draft := job.JobDraft
				draft.Schedule.MissedPolicy = policy
				var err error
				job, err = e.SaveJob(ctx, p, job.ID, job.Revision, draft)
				if err != nil {
					t.Fatal(err)
				}
				setScheduleAnchor(t, e, job.ID, anchor)
			}
			e.Options.DriveSource = nil // Missing account must be visible, not silent.
			if err := e.scheduleTick(ctx, anchor.Add(20*time.Minute+30*time.Second)); err != nil {
				t.Fatal(err)
			}
			runs, err := e.ListRuns(ctx, p, job.ID, "", 0, 50)
			if err != nil {
				t.Fatal(err)
			}
			if policy == "skip" {
				if runs.Total != 0 {
					t.Fatal("missed skip ran")
				}
				return
			}
			if runs.Total != 1 || runs.Items[0].State != "needs_login" {
				t.Fatalf("failure: %+v", runs)
			}
			inbox, err := e.Inbox(ctx, p)
			if err != nil || len(inbox.Failures) != 1 {
				t.Fatalf("inbox: %+v %v", inbox, err)
			}
		})
	}
}
func TestSchedulerRechecksRevisionAfterClaimAndPublishesNextTime(t *testing.T) {
	e, p, job, anchor := scheduledJob(t, true)
	ctx := context.Background()
	if err := e.claimOccurrence(ctx, job.ID, anchor.Add(61*time.Second)); err != nil {
		t.Fatal(err)
	}
	draft := job.JobDraft
	draft.Name = "Edited before dispatch"
	job, err := e.SaveJob(ctx, p, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.scheduleTick(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	runs, _ := e.ListRuns(ctx, p, job.ID, "", 0, 50)
	if runs.Total != 0 {
		t.Fatal("old claim queued after revision changed")
	}
	view, err := e.GetJob(ctx, p, job.ID)
	if err != nil || view.NextRunAt == nil || !view.NextRunAt.After(time.Now()) {
		t.Fatalf("next due missing: %+v %v", view, err)
	}
}
