package model

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/TeeJS/filebridge/v3/internal/onedrivelink"
	"github.com/TeeJS/filebridge/v3/internal/pathguard"
	"github.com/robfig/cron/v3"
)

// Version is replaced at build time for published images (-ldflags -X).
var Version = "3.0.0-dev"

var rootIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

func ValidRootID(value string) bool { return rootIDPattern.MatchString(value) }
func LoadTimeZone(value string) (*time.Location, error) {
	if value == "" || value == "Local" || len(value) > 100 {
		return nil, errors.New("choose an explicit IANA time zone")
	}
	return time.LoadLocation(value)
}

type Page[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
}
type Schedule struct {
	Kind         string `json:"kind"`
	EveryMinutes int    `json:"everyMinutes,omitempty"`
	Cron         string `json:"cron,omitempty"`
	TimeZone     string `json:"timeZone"`
	MissedPolicy string `json:"missedPolicy"`
}
type Compare struct {
	Mode      string `json:"mode"`
	Time      bool   `json:"time"`
	Size      bool   `json:"size"`
	Content   bool   `json:"content"`
	NewerOnly bool   `json:"newerOnly"`
}
type WebOptions struct {
	RuleID string `json:"ruleId"`
	// MaxItems is the owner's cap on new items per run; nil means every new item.
	MaxItems *int `json:"maxItems,omitempty"`
	// MaxCollections caps the drops (or whatever groups the site's items) that a run
	// opens and that still hold something new; nil means all of them.
	MaxCollections *int `json:"maxCollections,omitempty"`
	// DelaySeconds is the pause between pages and between downloads; nil means the
	// standard short pause between items only.
	DelaySeconds *int `json:"delaySeconds,omitempty"`
	// RandomDelay makes each pause a random length, from one second up to DelaySeconds.
	// Without DelaySeconds it does nothing.
	RandomDelay bool `json:"randomDelay,omitempty"`
}

// MaxWebItems is what "every new item" comes down to for one run. It matches the number
// of fetched items a job remembers, so one run never finds more than can be kept.
const MaxWebItems = 10000

func (w WebOptions) ItemLimit() int {
	if w.MaxItems == nil {
		return MaxWebItems
	}
	return *w.MaxItems
}

// CleanFolder turns a pasted folder into the form used inside a storage location:
// forward slashes, no drive letter and no slash at either end. A network path keeps its
// leading slashes, so it is refused instead of becoming a folder named after a server.
func CleanFolder(folder string) string {
	folder = strings.ReplaceAll(strings.TrimSpace(folder), `\`, "/")
	if len(folder) >= 2 && folder[1] == ':' && (folder[0]|0x20) >= 'a' && (folder[0]|0x20) <= 'z' {
		folder = folder[2:]
	}
	folder = strings.TrimRight(folder, "/")
	if strings.HasPrefix(folder, "//") {
		return folder
	}
	return strings.TrimPrefix(folder, "/")
}

type JobDraft struct {
	Name                string   `json:"name"`
	Provider            string   `json:"provider"`
	SourceURL           string   `json:"sourceUrl"`
	DestinationRootID   string   `json:"destinationRootId"`
	RelativeDestination string   `json:"relativeDestination"`
	IssueMonth          string   `json:"issueMonth,omitempty"`
	Enabled             bool     `json:"enabled"`
	Authority           string   `json:"authority"`
	AllowedHosts        []string `json:"allowedHosts"`
	Schedule            Schedule `json:"schedule"`
	Compare             Compare  `json:"compare"`
	SubfolderFromSource bool     `json:"subfolderFromSource"`
	// ExportGoogle saves Google documents as PDF or Excel files instead of skipping them.
	ExportGoogle bool     `json:"exportGoogle,omitempty"`
	Include      []string `json:"include"`
	Exclude      []string `json:"exclude"`
	// IDs of saved pattern groups whose patterns apply on top of Include and Exclude.
	IncludeGroups []string    `json:"includeGroups,omitempty"`
	ExcludeGroups []string    `json:"excludeGroups,omitempty"`
	Web           *WebOptions `json:"web,omitempty"`
}
type Job struct {
	JobDraft
	ID                string     `json:"id"`
	Revision          int64      `json:"revision"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
	NextRunAt         *time.Time `json:"nextRunAt,omitempty"`
	LastRun           *Run       `json:"lastRun,omitempty"`
	NeedsLogin        bool       `json:"needsLogin"`
	SourceURLRedacted bool       `json:"sourceUrlRedacted"`
}
type Root struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Path      string `json:"path"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// FilterGroup is a named set of file patterns that jobs can refer to.
type FilterGroup struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Patterns []string `json:"patterns"`
}

// FolderList is what a folder inside a storage location contains, folders only.
type FolderList struct {
	RootID    string   `json:"rootId"`
	Path      string   `json:"path"`
	Folders   []Folder `json:"folders"`
	Truncated bool     `json:"truncated"`
}
type Folder struct {
	Name   string `json:"name"`
	Usable bool   `json:"usable"`
}
type FolderCreated struct {
	RootID string `json:"rootId"`
	Path   string `json:"path"`
}
type Issue struct {
	Path     string `json:"path,omitempty"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Blocking bool   `json:"blocking"`
}
type PreviewAction struct {
	RelativePath string `json:"relativePath"`
	Action       string `json:"action"`
	Reason       string `json:"reason"`
	Bytes        *int64 `json:"bytes"`
	Overwrites   bool   `json:"overwrites"`
}
type Counts struct {
	Files      *int   `json:"files"`
	Bytes      *int64 `json:"bytes"`
	Overwrites *int   `json:"overwrites"`
	Deletions  int    `json:"deletions"`
	Unchanged  int    `json:"unchanged"`
}
type Preview struct {
	ID        string              `json:"id"`
	JobID     string              `json:"jobId"`
	Revision  int64               `json:"revision"`
	CreatedAt time.Time           `json:"createdAt"`
	Counts    Counts              `json:"counts"`
	Actions   Page[PreviewAction] `json:"actions"`
	Issues    []Issue             `json:"issues"`
}
type Proposal struct {
	DecidedBy           string     `json:"decidedBy,omitempty"`
	DecidedAt           *time.Time `json:"decidedAt,omitempty"`
	ID                  string     `json:"id"`
	JobID               string     `json:"jobId"`
	ExpectedRevision    int64      `json:"expectedRevision"`
	Proposer            string     `json:"proposer"`
	CreatedAt           time.Time  `json:"createdAt"`
	ExpiresAt           time.Time  `json:"expiresAt"`
	Status              string     `json:"status"`
	StaleReason         string     `json:"staleReason,omitempty"`
	SourceURL           string     `json:"sourceUrl"`
	PreviousSourceURL   string     `json:"previousSourceUrl"`
	IssueMonth          string     `json:"issueMonth,omitempty"`
	ResolvedDestination string     `json:"resolvedDestination"`
	RequestID           string     `json:"requestId"`
	Preview             Preview    `json:"preview"`
	RunID               string     `json:"runId,omitempty"`
}
type PreviewRequest struct {
	ExpectedRevision    int64   `json:"expectedRevision"`
	RequestID           string  `json:"requestId"`
	SourceURL           *string `json:"sourceUrl,omitempty"`
	IssueMonth          *string `json:"issueMonth,omitempty"`
	RelativeDestination *string `json:"relativeDestination,omitempty"`
}

// PreviewActivity says what a running preview is doing right now.
type PreviewActivity struct {
	JobID      string    `json:"jobId"`
	JobName    string    `json:"jobName"`
	Scheduled  bool      `json:"scheduled"`
	StartedAt  time.Time `json:"startedAt"`
	Phase      string    `json:"phase"`
	Detail     string    `json:"detail,omitempty"`
	Done       int       `json:"done"`
	Waiting    bool      `json:"waiting"` // in line, not started yet
	Cancelling bool      `json:"cancelling"`
}
type Progress struct {
	Phase          string  `json:"phase"`
	RelativePath   string  `json:"relativePath,omitempty"`
	FilesDone      int     `json:"filesDone"`
	FilesTotal     *int    `json:"filesTotal"`
	BytesDone      int64   `json:"bytesDone"`
	BytesTotal     *int64  `json:"bytesTotal"`
	BytesPerSecond float64 `json:"bytesPerSecond"`
}
type FileOutcome struct {
	RelativePath string `json:"relativePath"`
	State        string `json:"state"`
	Bytes        int64  `json:"bytes"`
	SHA256       string `json:"sha256,omitempty"`
	Message      string `json:"message,omitempty"`
}
type Run struct {
	ID         string     `json:"id"`
	JobID      string     `json:"jobId"`
	JobName    string     `json:"jobName"`
	Revision   int64      `json:"revision"`
	State      string     `json:"state"`
	Trigger    string     `json:"trigger"`
	ProposalID string     `json:"proposalId,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Files      int        `json:"files"`
	Bytes      int64      `json:"bytes"`
	Progress   *Progress  `json:"progress,omitempty"`
	Error      string     `json:"error,omitempty"`
	Warnings   []string   `json:"warnings"`
}
type RunDetail struct {
	Run
	Outcomes Page[FileOutcome] `json:"outcomes"`
	// Issues are the items the preview had to leave out because of an error.
	Issues []Issue `json:"issues"`
}
type Session struct {
	Role       string   `json:"role"`
	Name       string   `json:"name"`
	Scopes     []string `json:"scopes"`
	JobIDs     []string `json:"jobIds"`
	InstanceID string   `json:"instanceId"`
}
type Account struct {
	ID            string     `json:"id"`
	Provider      string     `json:"provider"`
	Label         string     `json:"label"`
	State         string     `json:"state"`
	LastCheckedAt *time.Time `json:"lastCheckedAt,omitempty"`
	LastRefreshAt *time.Time `json:"lastRefreshAt,omitempty"`
	ReconsentAt   *time.Time `json:"reconsentAt,omitempty"`
	Message       string     `json:"message,omitempty"`
}
type GoogleConfig struct {
	ClientID        string `json:"clientId"`
	ClientSecretSet bool   `json:"clientSecretSet"`
	RedirectURL     string `json:"redirectUrl"`
}
type SiteRule struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Hosts   []string `json:"hosts"`
	Valid   bool     `json:"valid"`
	Message string   `json:"message,omitempty"`
}
type Credential struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Scopes    []string   `json:"scopes"`
	JobIDs    []string   `json:"jobIds"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Revoked   bool       `json:"revoked"`
}
type Config struct {
	InstanceID        string       `json:"instanceId"`
	Version           string       `json:"version"`
	TimeZone          string       `json:"timeZone"`
	Roots             []Root       `json:"roots"`
	SchedulesPaused   bool         `json:"schedulesPaused"`
	MaxScans          int          `json:"maxScans"`
	MaxRuns           int          `json:"maxRuns"`
	PreviewHours      int          `json:"previewHours"`
	DeletionEnabled   bool         `json:"deletionEnabled"`
	WorkerAvailable   bool         `json:"workerAvailable"`
	WebhookConfigured bool         `json:"webhookConfigured"`
	Google            GoogleConfig `json:"google"`
	OneDrive          GoogleConfig `json:"oneDrive"`
	Scopes            []string     `json:"scopes"`
}
type Recovery struct {
	ID            string    `json:"id"`
	Version       int64     `json:"version"`
	RunID         string    `json:"runId"`
	RootID        string    `json:"rootId"`
	RelativePath  string    `json:"relativePath"`
	Message       string    `json:"message"`
	UpdatedAt     time.Time `json:"updatedAt"`
	ArtifactPaths []string  `json:"artifactPaths"`
}
type RecoveryReview struct {
	ID         string    `json:"id"`
	ReviewedAt time.Time `json:"reviewedAt"`
	ReviewedBy string    `json:"reviewedBy"`
}
type WebSeenItem struct {
	ID          string    `json:"id"`
	Version     int64     `json:"version"`
	ItemID      string    `json:"itemId"`
	IssuePeriod string    `json:"issuePeriod"`
	RunID       string    `json:"runId"`
	CompletedAt time.Time `json:"completedAt"`
}
type WebSeenPage struct {
	Page[WebSeenItem]
	JobID       string `json:"jobId"`
	JobRevision int64  `json:"jobRevision"`
	Scope       string `json:"scope"`
}
type WebSeenForget struct {
	JobID         string    `json:"jobId"`
	Forgotten     int       `json:"forgotten"`
	StalePreviews int       `json:"stalePreviews"`
	At            time.Time `json:"at"`
	By            string    `json:"by"`
}

// OwnedCollection is a drop the owner may already have, found by its folder.
type OwnedCollection struct {
	Number string `json:"number"`
	Folder string `json:"folder,omitempty"` // empty when only remembered
	Empty  bool   `json:"empty"`
	Owned  bool   `json:"owned"`
	// Filling is true when this job has put items there itself, so that the folder says
	// nothing about the drop being complete.
	Filling bool `json:"filling"`
}
type OwnedCollections struct {
	JobID       string            `json:"jobId"`
	JobRevision int64             `json:"jobRevision"`
	Scope       string            `json:"scope"`
	Items       []OwnedCollection `json:"items"`
	// Unmatched are folders whose names carry no drop number.
	Unmatched []string `json:"unmatched,omitempty"`
}
type OwnedCollectionsInput struct {
	ExpectedRevision int64    `json:"expectedRevision"`
	Scope            string   `json:"scope"`
	Numbers          []string `json:"numbers"`
}
type OwnedCollectionsSaved struct {
	Owned         int `json:"owned"`
	StalePreviews int `json:"stalePreviews"`
}

// WebSeenImport reports a 2.0 history import: how many items were newly marked
// as fetched, how many already were, and how many entries could not be used.
type WebSeenImport struct {
	JobID          string    `json:"jobId"`
	Imported       int       `json:"imported"`
	AlreadyFetched int       `json:"alreadyFetched"`
	Skipped        int       `json:"skipped"`
	StalePreviews  int       `json:"stalePreviews"`
	At             time.Time `json:"at"`
	By             string    `json:"by"`
}
type Inbox struct {
	Proposals  []Proposal `json:"proposals"`
	SignIns    []Account  `json:"signIns"`
	Failures   []Run      `json:"failures"`
	Recoveries []Recovery `json:"recoveries"`
	// Read lists the "proposal:<id>" and "run:<id>" entries above that the owner has read.
	Read []string `json:"read"`
}

func ID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("cryptographic random source unavailable")
	}
	return hex.EncodeToString(b[:])
}
func RequestKey(jobID, requestID string) string {
	sum := sha256.Sum256([]byte(jobID + "\x00" + requestID))
	return hex.EncodeToString(sum[:])
}

var monthPattern = regexp.MustCompile(`^\d{4}-(0[1-9]|1[0-2])$`)
var folderPattern = regexp.MustCompile(`^/(?:drive/(?:u/[0-9]+/)?)?folders/([A-Za-z0-9_-]+)/?$`)
var folderIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{3,200}$`)

func DriveFolderID(source string) (string, error) {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !strings.EqualFold(u.Hostname(), "drive.google.com") {
		return "", errors.New("use a Google Drive HTTPS folder link")
	}
	id := ""
	if match := folderPattern.FindStringSubmatch(u.Path); len(match) > 0 {
		id = match[1]
	} else if u.Path == "/open" {
		id = u.Query().Get("id")
	}
	if !folderIDPattern.MatchString(id) {
		return "", errors.New("Drive link must identify a folder")
	}
	return id, nil
}

func (j *JobDraft) Defaults(zone string) {
	j.RelativeDestination = CleanFolder(j.RelativeDestination)
	if j.Authority == "" {
		j.Authority = "approval"
	}
	if j.Schedule.Kind == "" {
		j.Schedule.Kind = "manual"
	}
	if j.Schedule.TimeZone == "" {
		j.Schedule.TimeZone = zone
	}
	if j.Schedule.MissedPolicy == "" {
		j.Schedule.MissedPolicy = "once"
	}
	if j.Compare.Mode == "" {
		j.Compare = Compare{Mode: "changed", Time: true, Size: true}
	}
	if j.AllowedHosts == nil {
		j.AllowedHosts = []string{}
	}
	if j.Include == nil {
		j.Include = []string{}
	}
	if j.Exclude == nil {
		j.Exclude = []string{}
	}
	if j.Provider == "drive" && len(j.AllowedHosts) == 0 {
		j.AllowedHosts = []string{"drive.google.com"}
	}
	if j.AllowedHosts == nil {
		j.AllowedHosts = []string{}
	}
	if j.Provider != "drive" {
		j.ExportGoogle = false
	}
	if j.Provider == "web" && j.Web == nil {
		j.Web = &WebOptions{}
	}
}

func (j JobDraft) Validate(roots []Root) map[string]string {
	fields := map[string]string{}
	if strings.TrimSpace(j.Name) == "" || len(j.Name) > 160 {
		fields["name"] = "Enter a name of at most 160 characters."
	}
	if j.Provider != "drive" && j.Provider != "onedrive" && j.Provider != "web" {
		fields["provider"] = "Choose Google Drive, OneDrive or Web."
	}
	if j.Authority != "approval" && j.Authority != "autonomous" {
		fields["authority"] = "Choose approval or bounded autonomous operation."
	}
	rootFound := false
	for _, root := range roots {
		if root.ID == j.DestinationRootID {
			rootFound = true
			if !root.Available {
				fields["destinationRootId"] = "The destination root is not mounted or accessible."
			}
		}
	}
	if !rootFound {
		fields["destinationRootId"] = "Choose a configured destination root."
	}
	if j.IssueMonth != "" && !monthPattern.MatchString(j.IssueMonth) {
		fields["issueMonth"] = "Use YYYY-MM."
	}
	if strings.HasPrefix(j.RelativeDestination, "//") {
		fields["relativeDestination"] = "Enter only the folder inside the storage location, without the server and share name."
	} else if _, err := j.ResolveDestination(time.Now().UTC()); err != nil {
		fields["relativeDestination"] = err.Error()
	}
	u, err := url.Parse(j.SourceURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Port() != "" {
		fields["sourceUrl"] = "Use an HTTPS URL without an embedded password or custom port."
	}
	if j.Provider == "drive" {
		if _, err := DriveFolderID(j.SourceURL); err != nil {
			fields["sourceUrl"] = err.Error()
		}
	}
	if j.Provider == "onedrive" {
		if _, err := onedrivelink.FolderID(j.SourceURL); err != nil {
			fields["sourceUrl"] = err.Error()
		}
	}
	// AllowedHosts is kept on stored jobs but limits nothing any more: a Drive job's
	// source is checked above, and a web job's browser may go to any public address.
	if _, err := LoadTimeZone(j.Schedule.TimeZone); err != nil {
		fields["schedule.timeZone"] = "Choose an IANA time zone, such as America/Denver."
	}
	if j.Schedule.MissedPolicy != "once" && j.Schedule.MissedPolicy != "skip" {
		fields["schedule.missedPolicy"] = "Choose once or skip for missed runs."
	}
	switch j.Schedule.Kind {
	case "manual":
	case "interval":
		if j.Schedule.EveryMinutes < 1 || j.Schedule.EveryMinutes > 525600 {
			fields["schedule.everyMinutes"] = "Choose an interval from 1 minute to one year."
		}
	case "cron":
		if _, err := Cron(j.Schedule); err != nil {
			fields["schedule.cron"] = "Use a valid five-field cron expression."
		}
	default:
		fields["schedule.kind"] = "Choose manual, interval or cron."
	}
	if j.Compare.Mode != "all" && j.Compare.Mode != "changed" {
		fields["compare.mode"] = "Choose changed files or all files."
	}
	if j.Provider == "web" {
		if j.Web == nil || j.Web.RuleID == "" {
			fields["web.ruleId"] = "Choose a valid site rule."
		}
		if j.Web != nil && (j.Web.ItemLimit() < 0 || j.Web.ItemLimit() > MaxWebItems) {
			fields["web.maxItems"] = "Leave this empty for every new item, or enter a number up to 10000. 0 fetches none."
		}
		if j.Web != nil && j.Web.MaxCollections != nil && (*j.Web.MaxCollections < 1 || *j.Web.MaxCollections > 1000) {
			fields["web.maxCollections"] = "Leave this empty for all drops, or enter a number from 1 to 1000."
		}
		if j.Web != nil && j.Web.DelaySeconds != nil && (*j.Web.DelaySeconds < 0 || *j.Web.DelaySeconds > 600) {
			fields["web.delaySeconds"] = "Leave this empty, or enter 0 to 600 seconds."
		}
	}
	return fields
}

func HostAllowed(host string, allowed []string) bool {
	for _, item := range allowed {
		if strings.EqualFold(host, item) {
			return true
		}
	}
	return false
}
func (j JobDraft) ResolveDestination(runDate time.Time) (string, error) {
	date := runDate
	if j.IssueMonth != "" {
		if !monthPattern.MatchString(j.IssueMonth) {
			return "", errors.New("issue month must use YYYY-MM")
		}
		var err error
		date, err = time.Parse("2006-01", j.IssueMonth)
		if err != nil {
			return "", err
		}
	}
	rel := strings.NewReplacer("{yyyy}", date.Format("2006"), "{mm}", date.Format("01"), "{dd}", date.Format("02")).Replace(j.RelativeDestination)
	if strings.ContainsAny(rel, "{}") {
		return "", errors.New("only {yyyy}, {mm} and {dd} date placeholders are supported")
	}
	if err := pathguard.Relative(rel); err != nil {
		return "", err
	}
	return rel, nil
}
func Cron(schedule Schedule) (cron.Schedule, error) {
	if strings.ContainsAny(schedule.Cron, "@=\r\n") {
		return nil, errors.New("use five cron fields and the separate time zone")
	}
	zone, err := LoadTimeZone(schedule.TimeZone)
	if err != nil {
		return nil, err
	}
	parsed, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(schedule.Cron)
	if err != nil {
		return nil, err
	}
	if spec, ok := parsed.(*cron.SpecSchedule); ok {
		spec.Location = zone
	}
	return parsed, nil
}
func RedactURL(source string) string {
	u, err := url.Parse(source)
	if err != nil {
		return "<redacted source>"
	}
	u.User = nil
	u.Path = "/redacted-source"
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
func RevisionError(want, got int64) error {
	return fmt.Errorf("job changed since revision %d (current revision %d)", want, got)
}
