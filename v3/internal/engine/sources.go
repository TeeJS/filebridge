package engine

import (
	"context"
	"net/http"
	"net/url"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/netguard"
	"github.com/TeeJS/filebridge/v3/internal/onedrive"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// sourceAccount names the account record a job signs in with.
func sourceAccount(job model.JobDraft) string {
	switch {
	case job.Provider == "web" && job.Web != nil && job.Web.RuleID != "":
		return job.Web.RuleID
	case job.Provider == "onedrive":
		return oneDriveID
	}
	return "google"
}

// folderSource reads the folders of a provider. Planning and runs use it the same way
// whichever it is.
func (e *Engine) folderSource(provider string) drive.Source {
	if e.Options.DriveSource != nil || provider != "onedrive" {
		return e.driveSource()
	}
	// Microsoft sends downloads to servers it does not list, so any public one is fine.
	return &onedrive.Client{HTTP: e.oneDriveHTTP(netguard.Policy{AnyPublicHost: true}), Token: e.oneDriveToken, ForceToken: e.forceOneDriveToken}
}

// folderStart says where in the source a job begins.
func folderStart(job model.JobDraft) (id, key string, err error) {
	if job.Provider == "onedrive" {
		id, err = onedrive.FolderID(job.SourceURL)
		return id, "", err
	}
	if id, err = model.DriveFolderID(job.SourceURL); err != nil {
		return "", "", err
	}
	source, err := url.Parse(job.SourceURL)
	if err != nil {
		return "", "", err
	}
	return id, source.Query().Get("resourcekey"), nil
}

func (e *Engine) jobProvider(ctx context.Context, jobID string) (string, error) {
	row, err := e.State.Get(ctx, "job", jobID)
	if err != nil {
		return "", err
	}
	job, err := store.Decode[jobRecord](row)
	return job.View.Provider, err
}

func (e *Engine) oneDriveHTTP(policy netguard.Policy) *http.Client {
	if e.Options.OneDriveHTTP != nil {
		return e.Options.OneDriveHTTP
	}
	return netguard.NewClient(policy)
}
