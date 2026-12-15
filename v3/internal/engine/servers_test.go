package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/smbsource"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func TestAServerIsSignedInToOnceForAllItsJobs(t *testing.T) {
	e, owner := testEngine(t)
	ctx := context.Background()
	checked := 0
	e.Options.CheckServer = func(_ context.Context, server string, login smbsource.Login) error {
		checked++
		if server != "tower" || (!login.Guest && login.Password != "right") {
			return &drive.Error{Code: "needs_login", Message: "no"}
		}
		return nil
	}
	draft := draftJob()
	draft.Provider, draft.SourceURL, draft.Authority = "unc", "//Tower/media/models/", "autonomous"
	job, err := e.SaveJob(ctx, owner, "", 0, draft)
	if err != nil || job.SourceURL != `\\Tower\media\models` {
		t.Fatal(job.SourceURL, err)
	}
	server := func() model.Account {
		t.Helper()
		accounts, err := e.Accounts(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		for _, account := range accounts {
			if account.ID == "unc:tower" {
				return account
			}
		}
		t.Fatal("the server has no card in Accounts")
		return model.Account{}
	}
	if server().State != "disconnected" {
		t.Fatal(server())
	}

	// A wrong password is not kept.
	if _, err = e.SaveServerLogin(ctx, owner, "tower", ServerLogin{User: "reader", Password: "wrong"}); err == nil || server().State != "disconnected" {
		t.Fatal("kept a refused sign-in", err)
	}
	if _, err = e.SaveServerLogin(ctx, owner, `\\tower\media`, ServerLogin{Guest: true}); err == nil {
		t.Fatal("accepted a path as a server name")
	}
	if _, err = e.SaveServerLogin(ctx, owner, "TOWER", ServerLogin{User: "reader", Password: "right"}); err != nil {
		t.Fatal(err)
	}
	if login, err := e.serverLogin(ctx, "Tower"); err != nil || login.User != "reader" || login.Password != "right" {
		t.Fatal("the saved sign-in is not used", err)
	}
	if shown, _ := json.Marshal(server()); strings.Contains(string(shown), "right") || strings.Contains(string(shown), "reader") {
		t.Fatal("Accounts shows the sign-in: ", string(shown))
	}
	if job, err = e.GetJob(ctx, owner, job.ID); err != nil || job.NeedsLogin {
		t.Fatal("the job still asks for a sign-in", err)
	}

	// After a refusal nothing tries again until the owner has entered it anew.
	e.serverRefused(ctx, "tower")
	var failure *Error
	if _, err = e.serverLogin(ctx, "tower"); !errors.As(err, &failure) || failure.Code != "needs_login" || server().State != "needs_login" {
		t.Fatal("a refused sign-in is used again", err)
	}

	// An agent may start the job but not point it at another folder.
	agent, _ := testAgent(t, e, job.ID, "Agent")
	other := `\\tower\private`
	if _, err = e.RunJob(ctx, agent, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "agent-other-folder", SourceURL: &other}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatal("an agent chose another network folder", err)
	}
	if _, err = e.RunJob(ctx, agent, job.ID, RunRequest{ExpectedRevision: job.Revision, RequestID: "agent-same-folder"}); !errors.As(err, &failure) || failure.Code != "needs_login" {
		t.Fatal("the run did not ask for a sign-in", err)
	}

	if err = e.ForgetServerLogin(ctx, owner, "tower"); err != nil {
		t.Fatal(err)
	}
	if _, err = e.serverAccount(ctx, "tower"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("the sign-in was kept", err)
	}
	if checked != 2 {
		t.Fatal("the server was asked ", checked, " times")
	}

	draft.Compare = model.Compare{Mode: "changed", Content: true}
	if _, err = e.SaveJob(ctx, owner, "", 0, draft); err == nil {
		t.Fatal("accepted a checksum comparison that a share cannot give")
	}
}
