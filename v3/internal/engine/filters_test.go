package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func TestFilterGroupsApplyLiveAndLeaveTheJobAlone(t *testing.T) {
	e, owner, job, _ := setupRun(t, false) // the source holds one file, model.stl
	ctx := context.Background()
	groups, err := e.FilterGroups(ctx, owner)
	if err != nil || len(groups) != 7 {
		t.Fatalf("starting groups: %+v %v", groups, err)
	}
	group, err := e.SaveFilterGroup(ctx, owner, "", FilterGroupInput{Name: " Print files ", Patterns: []string{"*.3mf", "", " *.stl ", "*.stl"}})
	if err != nil || group.Name != "Print files" || !slices.Equal(group.Patterns, []string{"*.3mf", "*.stl"}) {
		t.Fatalf("new group: %+v %v", group, err)
	}
	files := func(request string) int {
		t.Helper()
		proposal, err := e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: request})
		if err != nil {
			t.Fatal(err)
		}
		return *proposal.Preview.Counts.Files
	}
	draft := job.JobDraft
	draft.ExcludeGroups = []string{group.ID}
	if job, err = e.SaveJob(ctx, owner, job.ID, job.Revision, draft); err != nil {
		t.Fatal(err)
	}
	if got := files("group-excludes-stl"); got != 0 {
		t.Fatalf("the excluded group let %d files through", got)
	}
	// Editing the group changes what the job does without touching the job.
	if _, err = e.SaveFilterGroup(ctx, owner, group.ID, FilterGroupInput{Name: "Print files", Patterns: []string{"*.3mf"}}); err != nil {
		t.Fatal(err)
	}
	if got := files("group-no-longer-excludes"); got != 1 {
		t.Fatalf("the edited group was not used: %d files", got)
	}
	current, err := e.GetJob(ctx, owner, job.ID)
	if err != nil || current.Revision != job.Revision || len(current.Exclude) != 0 || !slices.Equal(current.ExcludeGroups, []string{group.ID}) {
		t.Fatalf("group patterns leaked into the job: %+v %v", current, err)
	}
	// A run saves nothing from the group into the job either.
	if _, err = e.RunJob(ctx, owner, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "run-with-a-group"}); err != nil {
		t.Fatal(err)
	}
	if current, _ = e.GetJob(ctx, owner, job.ID); current.Revision != job.Revision || len(current.Exclude) != 0 {
		t.Fatalf("running with a group changed the job: %+v", current)
	}

	var failure *Error
	if err = e.DeleteFilterGroup(ctx, owner, group.ID); !errors.As(err, &failure) || !strings.Contains(failure.Message, job.Name) {
		t.Fatal("a group in use was removed, or the job was not named:", err)
	}
	if err = e.DeleteFilterGroup(ctx, owner, "web"); err != nil {
		t.Fatal(err)
	}
	if groups, _ = e.FilterGroups(ctx, owner); len(groups) != 7 || slices.ContainsFunc(groups, func(g model.FilterGroup) bool { return g.ID == "web" }) {
		t.Fatalf("a removed starting group came back: %+v", groups)
	}
}

func TestFilterGroupIncludeNarrowsTheJob(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	draft := job.JobDraft
	draft.IncludeGroups = []string{"images"}
	job, err := e.SaveJob(ctx, owner, job.ID, job.Revision, draft)
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := e.Preview(ctx, owner, job.ID, model.PreviewRequest{ExpectedRevision: job.Revision, RequestID: "images-only"})
	if err != nil || *proposal.Preview.Counts.Files != 0 {
		t.Fatalf("an STL passed an images-only group: %+v %v", proposal.Preview.Counts, err)
	}
}

func TestFilterGroupRefusals(t *testing.T) {
	e, owner, job, _ := setupRun(t, false)
	ctx := context.Background()
	agent, _ := testAgent(t, e, job.ID, "Agent")
	good := FilterGroupInput{Name: "Mine", Patterns: []string{"*.zip"}}
	if _, err := e.SaveFilterGroup(ctx, agent, "", good); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent saved a group", err)
	}
	if err := e.DeleteFilterGroup(ctx, agent, "images"); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("agent removed a group", err)
	}
	for _, bad := range []FilterGroupInput{{Name: "", Patterns: good.Patterns}, {Name: "Empty", Patterns: []string{" "}}, {Name: "COMMON image files", Patterns: good.Patterns}} {
		if _, err := e.SaveFilterGroup(ctx, owner, "", bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if _, err := e.SaveFilterGroup(ctx, owner, "unknown", good); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("changed an unknown group", err)
	}
	draft := job.JobDraft
	draft.IncludeGroups = []string{"unknown"}
	if _, err := e.SaveJob(ctx, owner, job.ID, job.Revision, draft); err == nil {
		t.Fatal("a job was saved with an unknown group")
	}
}

// Losing the fetched-item history would download a whole site again.
func TestFilterGroupsKeepAWebJobsHistory(t *testing.T) {
	e, owner, job, _, _ := setupWeb(t)
	ctx := context.Background()
	_, before, err := webSeenContext(ctx, e.State, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	putSeenFixture(t, e, before, "/projects/model")
	draft := job.JobDraft
	draft.ExcludeGroups = []string{"temporary"}
	if job, err = e.SaveJob(ctx, owner, job.ID, job.Revision, draft); err != nil {
		t.Fatal(err)
	}
	if _, after, err := webSeenContext(ctx, e.State, job.ID); err != nil || after != before {
		t.Fatal("choosing a group started the history over", err)
	}
	if preview := webPreview(t, e, owner, job, "web-with-a-group"); len(preview.Preview.Actions.Items) != 0 {
		t.Fatal("a fetched item was offered again after choosing a group")
	}
}
