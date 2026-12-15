package engine

import (
	"context"
	"io"
	"net/http"
	"net/url"

	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/netguard"
	"github.com/TeeJS/filebridge/v3/internal/onedrive"
	"github.com/TeeJS/filebridge/v3/internal/smbsource"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/uncpath"
)

// sourceAccount names the account record a job signs in with.
func sourceAccount(job model.JobDraft) string {
	switch {
	case job.Provider == "web" && job.Web != nil && job.Web.RuleID != "":
		return job.Web.RuleID
	case job.Provider == "onedrive":
		return oneDriveID
	case job.Provider == "unc":
		source, _ := uncpath.Parse(job.SourceURL)
		return serverAccountID(source.Server)
	}
	return "google"
}

// agentMayLink reports whether an agent may bring a new source for a job. A link opens
// only what was shared; a network path could name anything the saved sign-in can read.
func agentMayLink(provider string) bool { return provider == "drive" || provider == "onedrive" }

// folderSource reads the folders of a provider. Planning and runs use it the same way
// whichever it is.
func (e *Engine) folderSource(provider string) drive.Source {
	if e.Options.DriveSource == nil && provider == "unc" {
		return &smbsource.Client{Login: e.serverLogin, Refused: e.serverRefused}
	}
	if e.Options.DriveSource != nil || provider != "onedrive" {
		return e.driveSource()
	}
	// Microsoft sends downloads to servers it does not list, so any public one is fine.
	return &onedrive.Client{HTTP: e.oneDriveHTTP(netguard.Policy{AnyPublicHost: true}), Token: e.oneDriveToken, ForceToken: e.forceOneDriveToken}
}

// closeSource ends the connection of a source that keeps one open.
func closeSource(source drive.Source) {
	if open, ok := source.(io.Closer); ok {
		open.Close()
	}
}

// folderStart says where in the source a job begins.
func folderStart(job model.JobDraft) (id, key string, err error) {
	if job.Provider == "unc" {
		source, err := uncpath.Parse(job.SourceURL)
		return source.String(), "", err
	}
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
