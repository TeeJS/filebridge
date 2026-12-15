package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// linkSource serves the file only from the new month's folder.
type linkSource struct{ *fakeSource }

func (s linkSource) Metadata(_ context.Context, id, _ string) (drive.File, error) {
	return drive.File{ID: id, Name: "Monthly drop", MIME: drive.FolderMIME}, nil
}
func (s linkSource) Children(_ context.Context, id, _ string) ([]drive.File, error) {
	if id != "next_month123" {
		return []drive.File{}, nil
	}
	return []drive.File{s.file}, nil
}

// This is what FileBridge is for: an agent brings the new link, and the files arrive
// without the owner doing anything.
func TestAgentLinkUpdateOnAutonomousJobNeedsNobody(t *testing.T) {
	e, owner, job, source := setupRun(t, true)
	ctx := context.Background()
	e.Options.DriveSource = linkSource{source}
	draft := job.JobDraft
	draft.RelativeDestination = "models/{yyyy}-{mm}"
	job, err := e.SaveJob(ctx, owner, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := testAgent(t, e, job.ID, "Agent")
	link, month := "https://drive.google.com/drive/folders/next_month123", "2027-01"
	request := RunRequest{ExpectedRevision: job.Revision, RequestID: "january-link-update", SourceURL: &link, IssueMonth: &month}
	run, err := e.RunJob(ctx, agent, job.ID, request)
	if err != nil {
		t.Fatal("the agent's link update needed a person:", err)
	}
	// A lost answer is asked for again with the revision the agent still knows.
	again, err := e.RunJob(ctx, agent, job.ID, request)
	if err != nil || again.ID != run.ID {
		t.Fatalf("retry did not return the same run: %+v %v", again, err)
	}
	e.execute(ctx, run.ID)
	finished, err := e.GetRun(ctx, owner, run.ID, 0, 50)
	if err != nil || finished.State != "succeeded" || finished.Files != 1 {
		t.Fatalf("run: %+v %v", finished, err)
	}
	data, err := os.ReadFile(filepath.Join(e.Options.Roots[0].Path, "models", "2027-01", "model.stl"))
	if err != nil || string(data) != "new" {
		t.Fatalf("file from the new link: %q %v", data, err)
	}
	saved, err := e.GetJob(ctx, owner, job.ID)
	if err != nil || saved.SourceURL != link || saved.IssueMonth != month || saved.Revision != job.Revision+1 {
		t.Fatalf("the new link was not saved on the job: %+v %v", saved, err)
	}
	if saved.Authority != "autonomous" || saved.RelativeDestination != draft.RelativeDestination || !saved.Enabled {
		t.Fatalf("the link update changed more than the link: %+v", saved)
	}
	inbox, err := e.Inbox(ctx, owner)
	if err != nil || len(inbox.Proposals) != 0 || len(inbox.Failures) != 0 {
		t.Fatalf("the owner was left with something to do: %+v %v", inbox, err)
	}
	if alerts, _ := e.State.Scan(ctx, store.Query{Kind: notificationKind}); alerts.Total != 0 {
		t.Fatal("an approval alert was queued for a link update that needs none")
	}
}

func TestAgentLinkUpdateInTwoStepsNeedsNobody(t *testing.T) {
	e, _, job, source := setupRun(t, true)
	ctx := context.Background()
	e.Options.DriveSource = linkSource{source}
	agent, _ := testAgent(t, e, job.ID, "Agent")
	link := "https://drive.google.com/drive/folders/next_month123"
	proposal, err := e.Preview(ctx, agent, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "two-step-update", SourceURL: &link})
	if err != nil || len(proposal.Preview.Actions.Items) != 1 {
		t.Fatalf("the agent cannot see what it may run: %+v %v", proposal, err)
	}
	if _, err = e.ApplyProposal(ctx, agent, proposal.ID); err != nil {
		t.Fatal("applying the agent's link update needed a person:", err)
	}
}

func TestAgentLinkUpdateLimits(t *testing.T) {
	ctx := context.Background()
	link := "https://drive.google.com/drive/folders/next_month123"
	t.Run("a job kept on approval", func(t *testing.T) {
		e, _, job, _ := setupRun(t, false)
		agent, _ := testAgent(t, e, job.ID, "Agent")
		if _, err := e.RunJob(ctx, agent, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "approval-job-run", SourceURL: &link}); !errors.Is(err, auth.ErrForbidden) {
			t.Fatal("an agent ran a job that needs approval", err)
		}
	})
	t.Run("the destination", func(t *testing.T) {
		e, owner, job, _ := setupRun(t, true)
		agent, _ := testAgent(t, e, job.ID, "Agent")
		folder := "somewhere-else"
		if _, err := e.Preview(ctx, agent, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "agent-moves-folder", RelativeDestination: &folder}); !errors.Is(err, auth.ErrForbidden) {
			t.Fatal("an agent changed the destination", err)
		}
		// Nor may it apply the owner's own unapproved destination preview.
		proposal, err := e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "owner-tries-folder", RelativeDestination: &folder, SourceURL: &link})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = e.ApplyProposal(ctx, agent, proposal.ID); !errors.Is(err, auth.ErrForbidden) {
			t.Fatal("an agent applied an unapproved destination change", err)
		}
	})
	t.Run("a credential that may only run", func(t *testing.T) {
		e, _, job, _ := setupRun(t, true)
		_, token, err := e.Auth.Create(ctx, "Runner", []string{"jobs:run"}, []string{job.ID}, nil)
		if err != nil {
			t.Fatal(err)
		}
		runner, _ := e.Auth.Authenticate(ctx, "Bearer "+token)
		if _, err = e.RunJob(ctx, runner, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "runner-changes-link", SourceURL: &link}); !errors.Is(err, auth.ErrForbidden) {
			t.Fatal("jobs:run alone changed the link", err)
		}
	})
}
