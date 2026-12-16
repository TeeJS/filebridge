// Package engine is the shared authority for browser, REST and MCP operations.
// Importing it never starts a scheduler. Start is an explicit runtime operation.
package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

type Error struct {
	Code, Message       string
	Fields              map[string]string
	retryWithoutAttempt bool
}

func (e *Error) Error() string        { return e.Message }
func fail(code, message string) error { return &Error{Code: code, Message: message} }
func validation(fields map[string]string) error {
	return &Error{Code: "validation", Message: "Correct the highlighted settings.", Fields: fields}
}

type Options struct {
	ManagementToken, DataDirectory, TimeZone, WorkerURL, PublicURL string
	Roots                                                          []model.Root
	SecretFiles                                                    []string
	GoogleHTTP, OneDriveHTTP                                       *http.Client
	DriveSource                                                    drive.Source
	Worker                                                         *browserworker.Client
	WorkerSpool                                                    string
	WebMaxFileBytes                                                int64
}
type settings struct {
	InstanceID, TimeZone string
	SchedulerSecret      string
	SchedulesPaused      bool
	WebhookURL           string
	WebhookRevision      string
	// Zero in these three means that the owner never chose; see limits.go.
	MaxScans, MaxRuns, PreviewHours int
}
type jobRecord struct {
	View           model.Job      `json:"view"`
	OwnerID        string         `json:"ownerId"`
	ScheduleAnchor time.Time      `json:"scheduleAnchor"`
	Legacy         map[string]any `json:"legacy,omitempty"`
}
type rootHandle struct {
	view    model.Root
	root    *os.Root
	writer  *transfer.Writer
	binding transfer.RootBinding
	marker  []byte
}

type Engine struct {
	State                    *store.Store
	Auth                     *auth.Manager
	Events                   events.Bus
	InstanceID               string
	Options                  Options
	mu                       sync.Mutex
	oauthMu                  sync.Mutex
	scheduleMu               sync.Mutex
	workerMu                 sync.Mutex
	webLoginMu               sync.Mutex
	loginCancels             map[string]map[string]context.CancelFunc
	closed                   bool
	rootEnrollmentFault      func(string) error
	rootEnrollmentMu         sync.Mutex
	notificationMu           sync.Mutex
	notificationHTTP         *http.Client // Test-only transport seam; production uses netguard.
	notificationEnqueueFault func() error
	enrolling                bool
	workerHealthUntil        time.Time
	workerHealthValue        browserworker.Health
	workerHealthError        error
	wake                     chan struct{}
	stop                     context.CancelFunc
	wg                       sync.WaitGroup
	cancels                  map[string]context.CancelFunc
	previewing               map[string]string
	previewLine              []*previewTicket
	limits                   workLimits // guarded by mu
	activityMu               sync.Mutex
	activity                 map[string]*previewActivity
	roots                    map[string]*rootHandle
}

func New(ctx context.Context, state *store.Store, options Options) (_ *Engine, resultErr error) {
	if options.WebMaxFileBytes == 0 {
		options.WebMaxFileBytes = 32 << 30
	}
	if options.WebMaxFileBytes < 1 || options.WebMaxFileBytes > 1<<40 {
		return nil, errors.New("web file size limit must be between one byte and one TiB")
	}
	if options.TimeZone == "" {
		options.TimeZone = "America/Denver"
	}
	if _, err := model.LoadTimeZone(options.TimeZone); err != nil {
		return nil, errors.New("instance time zone is invalid")
	}
	e := &Engine{State: state, Options: options, roots: map[string]*rootHandle{}, wake: make(chan struct{}, 1), cancels: map[string]context.CancelFunc{}, previewing: map[string]string{}, loginCancels: map[string]map[string]context.CancelFunc{}}
	defer func() {
		if resultErr != nil {
			e.Close()
		}
	}()
	var saved settings
	err := state.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "settings", "main")
		if errors.Is(err, store.ErrNotFound) {
			secret, err := auth.GenerateToken()
			if err != nil {
				return err
			}
			saved = settings{InstanceID: model.ID(), TimeZone: options.TimeZone, SchedulerSecret: secret}
			r, err = store.Encode("settings", "main", saved)
			if err != nil {
				return err
			}
			_, err = tx.Put(ctx, r, 0)
			return err
		}
		if err != nil {
			return err
		}
		saved, err = store.Decode[settings](r)
		if err != nil {
			return err
		}
		if saved.SchedulerSecret == "" {
			saved.SchedulerSecret, err = auth.GenerateToken()
			if err != nil {
				return err
			}
			next, err := store.Encode("settings", "main", saved)
			if err != nil {
				return err
			}
			_, err = tx.Put(ctx, next, r.Version)
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	e.InstanceID = saved.InstanceID
	e.limits = saved.limits()
	e.Auth, err = auth.New(state, saved.InstanceID, options.ManagementToken, saved.SchedulerSecret)
	if err != nil {
		return nil, err
	}
	e.Options.ManagementToken = ""
	if options.Worker != nil && options.WorkerSpool != "" {
		if overlaps(canonicalPath(options.WorkerSpool), canonicalPath(options.DataDirectory)) {
			return nil, errors.New("worker spool must be separate from engine state")
		}
		for _, secret := range options.SecretFiles {
			if overlaps(canonicalPath(options.WorkerSpool), canonicalPath(secret)) {
				return nil, errors.New("worker spool must not contain engine secrets")
			}
		}
	}
	for _, root := range options.Roots {
		if !model.ValidRootID(root.ID) || e.roots[root.ID] != nil {
			return nil, errors.New("destination root IDs must be unique lower-case names (1-40 letters/digits/hyphens, starting with a letter)")
		}
		if !filepath.IsAbs(root.Path) {
			return nil, errors.New("destination roots require absolute paths")
		}
		absolute, err := filepath.Abs(root.Path)
		if err != nil {
			return nil, err
		}
		root.Path = absolute
		if options.WorkerSpool != "" && overlaps(canonicalPath(absolute), canonicalPath(options.WorkerSpool)) {
			return nil, errors.New("worker spool and destinations must be separate")
		}
		if overlaps(canonicalPath(absolute), canonicalPath(options.DataDirectory)) {
			return nil, errors.New("destination roots must not contain or sit inside the engine state directory")
		}
		for _, secret := range options.SecretFiles {
			if overlaps(canonicalPath(absolute), canonicalPath(secret)) {
				return nil, errors.New("destination roots must not contain secret files")
			}
		}
		for _, other := range e.roots {
			if overlaps(canonicalPath(absolute), canonicalPath(other.view.Path)) {
				return nil, errors.New("destination roots must not overlap each other")
			}
		}
		handle := &rootHandle{view: root}
		handle.view.Available = false
		handle.root, err = os.OpenRoot(absolute)
		if err != nil {
			handle.view.Reason = "Destination root is not mounted or accessible."
		} else {
			e.initializeRootBinding(ctx, root.ID, handle)
		}
		if handle.view.Label == "" {
			handle.view.Label = root.ID
		}
		e.roots[root.ID] = handle
	}
	return e, nil
}
func canonicalPath(value string) string {
	if value == "" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(value)
	if err == nil {
		return resolved
	}
	return value
}
func overlaps(a, b string) bool {
	if b == "" {
		return false
	}
	b, _ = filepath.Abs(b)
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err == nil && (rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")) {
			return true
		}
	}
	return false
}
func (e *Engine) Close() error {
	e.Stop()
	e.rootEnrollmentMu.Lock()
	defer e.rootEnrollmentMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	var first error
	e.closed = true
	for _, views := range e.loginCancels {
		for _, cancel := range views {
			cancel()
		}
	}
	e.loginCancels = map[string]map[string]context.CancelFunc{}
	for _, root := range e.roots {
		if root.root != nil {
			if err := root.root.Close(); first == nil {
				first = err
			}
			root.root = nil
		}
	}
	return first
}
func (e *Engine) require(ctx context.Context, p auth.Principal, scope, jobID string) error {
	current, err := e.Auth.Revalidate(ctx, p)
	if err != nil {
		return err
	}
	if !current.Can(scope, jobID) {
		return auth.ErrForbidden
	}
	return nil
}
func (e *Engine) requireList(ctx context.Context, p auth.Principal, scope, jobID string) error {
	if jobID != "" {
		return e.require(ctx, p, scope, jobID)
	}
	current, err := e.Auth.Revalidate(ctx, p)
	if err != nil {
		return err
	}
	if !current.HasScope(scope) {
		return auth.ErrForbidden
	}
	return nil
}
func (e *Engine) admin(ctx context.Context, p auth.Principal) error {
	if err := e.require(ctx, p, "", ""); err != nil {
		return err
	}
	if p.Role != "admin" {
		return auth.ErrForbidden
	}
	return nil
}
func (e *Engine) rootViews() []model.Root {
	out := []model.Root{}
	for _, configured := range e.Options.Roots {
		e.mu.Lock()
		if root := e.roots[configured.ID]; root != nil {
			out = append(out, root.view)
		}
		e.mu.Unlock()
	}
	for i := range out {
		if _, _, err := e.Root(out[i].ID); err != nil {
			out[i].Available = false
			out[i].Reason = safeMessage(err)
		}
	}
	return out
}
func (e *Engine) settings(ctx context.Context) (settings, error) {
	r, err := e.State.Get(ctx, "settings", "main")
	if err != nil {
		return settings{}, err
	}
	return store.Decode[settings](r)
}
func (e *Engine) Config(ctx context.Context, p auth.Principal) (model.Config, error) {
	if err := e.requireList(ctx, p, "jobs:read", ""); err != nil {
		return model.Config{}, err
	}
	saved, err := e.settings(ctx)
	if err != nil {
		return model.Config{}, err
	}
	google, err := e.googleConfig(ctx)
	if err != nil {
		return model.Config{}, err
	}
	oneDrive, err := e.oneDriveConfig(ctx)
	if err != nil {
		return model.Config{}, err
	}
	roots := e.rootViews()
	scopes := auth.GrantableScopes
	if p.Role != "admin" {
		google, oneDrive = model.GoogleConfig{}, model.GoogleConfig{}
		scopes = []string{}
		roots = []model.Root{}
	}
	health, healthErr := e.workerHealth(ctx)
	limits := saved.limits()
	return model.Config{MaxScans: limits.scans, MaxRuns: limits.runs, PreviewHours: limits.previewHours, InstanceID: e.InstanceID, Version: model.Version, TimeZone: saved.TimeZone, Roots: roots, SchedulesPaused: saved.SchedulesPaused, DeletionEnabled: false, WorkerAvailable: healthErr == nil && health.BrowserAvailable, WebhookConfigured: saved.WebhookURL != "", Google: google, OneDrive: oneDrive, Scopes: scopes}, nil
}

type ConfigPatch struct {
	TimeZone        *string `json:"timeZone,omitempty"`
	SchedulesPaused *bool   `json:"schedulesPaused,omitempty"`
	WebhookURL      *string `json:"webhookUrl,omitempty"`
	MaxScans        *int    `json:"maxScans,omitempty"`
	MaxRuns         *int    `json:"maxRuns,omitempty"`
	PreviewHours    *int    `json:"previewHours,omitempty"`
}

func (e *Engine) PatchConfig(ctx context.Context, p auth.Principal, patch ConfigPatch) (model.Config, error) {
	if err := e.admin(ctx, p); err != nil {
		return model.Config{}, err
	}
	if patch.TimeZone != nil {
		if _, err := model.LoadTimeZone(*patch.TimeZone); err != nil {
			return model.Config{}, validation(map[string]string{"timeZone": "Choose an IANA time zone."})
		}
	}
	if problems := patch.limitProblems(); len(problems) > 0 {
		return model.Config{}, validation(problems)
	}
	var limits workLimits
	if patch.WebhookURL != nil {
		if *patch.WebhookURL != "" {
			if _, err := notificationURL(*patch.WebhookURL); err != nil {
				return model.Config{}, &Error{Code: "validation", Message: "Use a public HTTPS webhook on port 443 without a username, password or URL fragment.", Fields: map[string]string{"webhookUrl": "Choose a public HTTPS address."}}
			}
		}
		e.notificationMu.Lock()
		defer e.notificationMu.Unlock()
	}
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		owner, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if owner.Role != "admin" {
			return auth.ErrForbidden
		}
		r, err := tx.Get(ctx, "settings", "main")
		if err != nil {
			return err
		}
		value, err := store.Decode[settings](r)
		if err != nil {
			return err
		}
		if patch.TimeZone != nil {
			value.TimeZone = *patch.TimeZone
		}
		if patch.SchedulesPaused != nil {
			value.SchedulesPaused = *patch.SchedulesPaused
		}
		if patch.MaxScans != nil {
			value.MaxScans = *patch.MaxScans
		}
		if patch.MaxRuns != nil {
			value.MaxRuns = *patch.MaxRuns
		}
		if patch.PreviewHours != nil {
			value.PreviewHours = *patch.PreviewHours
		}
		limits = value.limits()
		if patch.WebhookURL != nil {
			if value.WebhookURL != *patch.WebhookURL {
				value.WebhookRevision = model.ID()
				// The revision fence remains effective even if optional cleanup fails.
				_ = cancelNotifications(ctx, tx)
			}
			value.WebhookURL = *patch.WebhookURL
		}
		next, err := store.Encode("settings", "main", value)
		if err != nil {
			return err
		}
		_, err = tx.Put(ctx, next, r.Version)
		return err
	})
	if err != nil {
		return model.Config{}, err
	}
	e.setLimits(limits)
	e.Events.Publish(events.Change{Kind: "settings"})
	return e.Config(ctx, p)
}

func (e *Engine) GetJob(ctx context.Context, p auth.Principal, id string) (model.Job, error) {
	if err := e.require(ctx, p, "jobs:read", id); err != nil {
		return model.Job{}, err
	}
	r, err := e.State.Get(ctx, "job", id)
	if err != nil {
		return model.Job{}, err
	}
	if r.State == "deleted" {
		return model.Job{}, store.ErrNotFound
	}
	saved, err := store.Decode[jobRecord](r)
	if err != nil {
		return model.Job{}, err
	}
	view, err := e.latestRun(ctx, saved.View)
	if err != nil {
		return model.Job{}, err
	}
	return e.jobView(p, view), nil
}
func (e *Engine) jobView(p auth.Principal, job model.Job) model.Job {
	if p.Role != "admin" {
		redacted := model.RedactURL(job.SourceURL)
		job.SourceURLRedacted = redacted != job.SourceURL
		job.SourceURL = redacted
	}
	return job
}
func page[T any](values []T, offset, limit int) model.Page[T] {
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	total := len(values)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return model.Page[T]{Items: values[offset:end], Total: total, Offset: offset, Limit: limit}
}
func (e *Engine) ListJobs(ctx context.Context, p auth.Principal, offset, limit int, provider string, enabledFilter ...*bool) (model.Page[model.Job], error) {
	if err := e.requireList(ctx, p, "jobs:read", ""); err != nil {
		return model.Page[model.Job]{}, err
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "job", ExcludeStates: []string{"deleted"}, Limit: 100000})
	if err != nil {
		return model.Page[model.Job]{}, err
	}
	if rows.Total > len(rows.Items) {
		return model.Page[model.Job]{}, fail("unavailable", "Job index exceeds this installation's supported limit.")
	}
	views := []model.Job{}
	for _, r := range rows.Items {
		saved, err := store.Decode[jobRecord](r)
		if err != nil {
			return model.Page[model.Job]{}, err
		}
		if !p.Can("jobs:read", saved.View.ID) || (provider != "" && saved.View.Provider != provider) {
			continue
		}
		if len(enabledFilter) > 0 && enabledFilter[0] != nil && saved.View.Enabled != *enabledFilter[0] {
			continue
		}
		views = append(views, e.jobView(p, saved.View))
	}
	result := page(views, offset, limit)
	for i := range result.Items {
		view, err := e.latestRun(ctx, result.Items[i])
		if err != nil {
			return model.Page[model.Job]{}, err
		}
		result.Items[i] = view
	}
	return result, nil
}
func (e *Engine) SaveJob(ctx context.Context, p auth.Principal, id string, expected int64, draft model.JobDraft) (model.Job, error) {
	if err := e.admin(ctx, p); err != nil {
		return model.Job{}, err
	}
	settings, err := e.settings(ctx)
	if err != nil {
		return model.Job{}, err
	}
	draft.Defaults(settings.TimeZone)
	if fields := draft.Validate(e.rootViews()); len(fields) != 0 {
		return model.Job{}, validation(fields)
	}
	if draft.Provider == "web" {
		r, err := e.State.Get(ctx, "rule", draft.Web.RuleID)
		if err != nil || r.State != "valid" {
			return model.Job{}, validation(map[string]string{"web.ruleId": "Choose a configured valid site rule."})
		}
	}
	creating := id == ""
	if creating {
		if expected != 0 {
			return model.Job{}, store.ErrConflict
		}
		id = model.ID()
	}
	var result model.Job
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		old, err := tx.Get(ctx, "job", id)
		var saved jobRecord
		if errors.Is(err, store.ErrNotFound) {
			if !creating {
				return store.ErrNotFound
			}
			if expected != 0 {
				return store.ErrConflict
			}
			saved = jobRecord{View: model.Job{ID: id, CreatedAt: time.Now().UTC()}, OwnerID: e.InstanceID, ScheduleAnchor: time.Now().UTC()}
		} else if err != nil {
			return err
		} else {
			if old.State == "deleted" {
				return store.ErrNotFound
			}
			saved, err = store.Decode[jobRecord](old)
			if err != nil {
				return err
			}
			if saved.View.Revision != expected {
				return store.ErrConflict
			}
		}
		for _, state := range []string{"queued", "running"} {
			active, err := tx.Scan(ctx, store.Query{Kind: "run", JobID: id, State: state, Limit: 1})
			if err != nil {
				return err
			}
			if active.Total > 0 {
				return fail("revision_conflict", "Cancel or finish the queued/running job before editing it.")
			}
		}
		if _, err = withFilterGroups(ctx, tx, draft); err != nil {
			return err
		}
		if saved.View.Schedule != draft.Schedule {
			saved.ScheduleAnchor = time.Now().UTC()
		}
		saved.View.JobDraft = draft
		saved.View.Revision = expected + 1
		saved.View.UpdatedAt = time.Now().UTC()
		saved.View.SourceURLRedacted = false
		next, err := store.Encode("job", id, saved)
		if err != nil {
			return err
		}
		next.State = "disabled"
		if draft.Enabled {
			next.State = "enabled"
		}
		_, err = tx.Put(ctx, next, old.Version)
		result = saved.View
		return err
	})
	if err != nil {
		return model.Job{}, err
	}
	e.Events.Publish(events.Change{Kind: "job", ID: id, JobID: id})
	return result, nil
}
func (e *Engine) DeleteJob(ctx context.Context, p auth.Principal, id string, expected int64) error {
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		r, err := tx.Get(ctx, "job", id)
		if err != nil {
			return err
		}
		saved, err := store.Decode[jobRecord](r)
		if err != nil {
			return err
		}
		if saved.View.Revision != expected {
			return store.ErrConflict
		}
		for _, state := range []string{"queued", "running"} {
			runs, err := tx.Scan(ctx, store.Query{Kind: "run", JobID: id, State: state, Limit: 1})
			if err != nil {
				return err
			}
			if runs.Total > 0 {
				return fail("revision_conflict", "Cancel or finish the run before removing this job.")
			}
		}
		r.State = "deleted"
		_, err = tx.Put(ctx, r, r.Version)
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "job", ID: id, JobID: id})
	}
	return err
}
func (e *Engine) Recoveries(ctx context.Context, p auth.Principal) ([]model.Recovery, error) {
	if err := e.requireList(ctx, p, "runs:read", ""); err != nil {
		return nil, err
	}
	if p.Role != "admin" {
		return []model.Recovery{}, nil
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "intent", State: "needs_review", Limit: 100000})
	if err != nil {
		return nil, err
	}
	out := []model.Recovery{}
	for _, r := range rows.Items {
		value, err := store.Decode[transfer.Intent](r)
		if err != nil {
			return nil, err
		}
		artifacts, err := value.RecoveryArtifactPaths()
		if err != nil || value.ID != r.ID || value.State != "needs_review" {
			return nil, fail("unavailable", "A recovery record could not be validated; preserve the state and review it offline.")
		}
		out = append(out, model.Recovery{ID: value.ID, Version: r.Version, RunID: value.RunID, RootID: value.RootID, RelativePath: value.RelativePath, Message: value.Fault, UpdatedAt: value.UpdatedAt, ArtifactPaths: artifacts})
	}
	return out, nil
}
func (e *Engine) Root(id string) (*os.Root, *transfer.Writer, error) {
	root, writer, _, err := e.rootWithBinding(id, nil)
	return root, writer, err
}
func (e *Engine) beginPreview(jobID string, p auth.Principal) (func(), error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.claimPreview(jobID, p)
}

// claimPreview takes a place or says why there is none. The caller holds e.mu.
func (e *Engine) claimPreview(jobID string, p auth.Principal) (func(), error) {
	if _, exists := e.previewing[jobID]; exists {
		return nil, previewBusy("A preview for this job is already running; retry with the same request ID after it finishes.")
	}
	if len(e.previewing) > e.limits.scans { // one more than the limit: the scheduled one
		return nil, previewBusy("Preview capacity is busy; retry shortly with the same request ID.")
	}
	nonSystem := 0
	for _, role := range e.previewing {
		if role != "system" {
			nonSystem++
		}
		if p.Role == "system" && role == "system" {
			return nil, previewBusy("A scheduled preview is already running.")
		}
		if p.Role != "admin" && p.Role != "system" && role != "admin" && role != "system" {
			return nil, previewBusy("An agent preview is already running; retry shortly.")
		}
	}
	// Whoever is waiting in line goes before a newcomer.
	if p.Role != "system" && nonSystem+len(e.previewLine) >= e.limits.scans {
		return nil, previewBusy("Owner/agent preview capacity is busy; retry shortly.")
	}
	e.previewing[jobID] = p.Role
	return func() { e.releasePreview(jobID) }, nil
}
func (e *Engine) DebugState() string {
	return fmt.Sprintf("FileBridge %s instance %s", model.Version, e.InstanceID)
}
