// Package browserworker is the engine's client for the private browser worker
// (docs/worker-api-v1.md, worker/src/protocol.ts). It talks to one operator-configured
// worker address with one bearer token, validates everything the worker sends back, and
// verifies staged files through a rooted, read-only view of the spool. It never writes
// to the state database or to a destination.
package browserworker

import "time"

// Protocol is the worker contract version this client speaks.
const Protocol = 1

// Locator selects an element by CSS selector or by accessible role and name.
type Locator struct {
	By       string `json:"by"`
	Selector string `json:"selector,omitempty"`
	Role     string `json:"role,omitempty"`
	Name     string `json:"name,omitempty"`
	Exact    *bool  `json:"exact,omitempty"`
}

type RuleAuth struct {
	LoginURL             string   `json:"loginUrl"`
	SignedInSelector     string   `json:"signedInSelector"`
	LoggedOutURLIncludes []string `json:"loggedOutUrlIncludes"`
	Hosts                []string `json:"hosts,omitempty"`
}

type RuleListing struct {
	ItemSelector           string             `json:"itemSelector"`
	CollectionSelector     string             `json:"collectionSelector,omitempty"`
	CollectionItemSelector string             `json:"collectionItemSelector,omitempty"`
	CollectionNameSelector string             `json:"collectionNameSelector,omitempty"`
	CollectionNumbers      []CollectionNumber `json:"collectionNumbers,omitempty"`
	MaxScrolls             *int               `json:"maxScrolls,omitempty"`
}

// CollectionNumber says how to read {number} from a collection's path: the digits after
// Prefix, with Label in front. "/drops/extra-drop-" and "E" make E11.
type CollectionNumber struct {
	Prefix string `json:"prefix"`
	Label  string `json:"label"`
}

type RuleItem struct {
	NameSelector string    `json:"nameSelector,omitempty"`
	DateSelector string    `json:"dateSelector,omitempty"`
	Prepare      []Locator `json:"prepare"`
	Download     Locator   `json:"download"`
	DownloadRows string    `json:"downloadRows,omitempty"`
}

// Rule is a declarative site rule. The worker validates it; this package only carries it.
type Rule struct {
	Protocol      int         `json:"protocol"`
	ID            string      `json:"id"`
	Name          string      `json:"name"`
	Hosts         []string    `json:"hosts"`
	Auth          RuleAuth    `json:"auth"`
	Listing       RuleListing `json:"listing"`
	Item          RuleItem    `json:"item"`
	PathPattern   string      `json:"pathPattern"`
	// DownloadHosts and Auth.Hosts are read from older rules and limit nothing.
	DownloadHosts []string `json:"downloadHosts,omitempty"`
}

type AllowedHosts struct {
	Navigate []string `json:"navigate"`
	Download []string `json:"download"`
}

type Limits struct {
	DownloadStartMs int64 `json:"downloadStartMs"`
	ItemMaxMs       int64 `json:"itemMaxMs"`
	MaxFileBytes    int64 `json:"maxFileBytes"`
	ItemDelayMs     int64 `json:"itemDelayMs"`
	FileDelayMs     int64 `json:"fileDelayMs,omitempty"`
	// RandomDelay makes the two delays above the longest pause instead of the exact one.
	RandomDelay bool `json:"randomDelay,omitempty"`
}

// Task kinds.
const (
	KindPreview = "preview"
	KindCrawl   = "crawl"
)

type Task struct {
	Protocol     int          `json:"protocol"`
	TaskID       string       `json:"taskId"`
	Kind         string       `json:"kind"`
	Profile      string       `json:"profile"`
	StartURL     string       `json:"startUrl"`
	Rule         Rule         `json:"rule"`
	AllowedHosts AllowedHosts `json:"allowedHosts"`
	SeenItemIDs  []string     `json:"seenItemIds"`
	// ItemIDs, when not nil, restricts the task to these previewed identities.
	ItemIDs  []string `json:"itemIds,omitempty"`
	MaxItems int      `json:"maxItems"`
	// MaxCollections, when positive, is how many collections (a site's drops, say) that
	// still hold something new a preview may open. DoneCollectionIDs are finished.
	MaxCollections    int      `json:"maxCollections,omitempty"`
	DoneCollectionIDs []string `json:"doneCollectionIds,omitempty"`
	// OwnedCollections are numbers of collections that are never opened.
	OwnedCollections []string `json:"ownedCollections,omitempty"`
	// CollectionIDs are the only collections a crawl opens, when given.
	CollectionIDs []string `json:"collectionIds,omitempty"`
	RunDate       string   `json:"runDate"`
	IssueDate     string   `json:"issueDate,omitempty"`
	Limits        Limits   `json:"limits"`
}

// Event types.
const (
	EventPhase      = "phase"
	EventCollection = "collection"
	EventProgress   = "progress"
	EventItem       = "item"
	EventItemStart  = "item-start"
	EventFileStaged = "file-staged"
	EventItemDone   = "item-done"
	EventNeedsLogin = "needs-login"
	EventBlocked    = "blocked-request"
	EventFatal      = "fatal"
	EventEnd        = "end"
)

// Event is one line of a task stream. Text fields are provider-controlled and are
// length-checked and stripped of control characters before a caller sees them; they
// are still untrusted and must be re-validated before use as a path.
type Event struct {
	// Path expansion needs the original provider text, while the public display
	// fields are cleaned. These inputs never become JSON output or paths directly.
	RawName            string   `json:"-"`
	RawCollection      string   `json:"-"`
	Type               string   `json:"type"`
	TaskID             string   `json:"taskId"`
	ItemID             string   `json:"itemId,omitempty"`
	Collection         string   `json:"collection,omitempty"`
	CollectionID       string   `json:"collectionId,omitempty"`
	Done               bool     `json:"done,omitempty"` // a collection with nothing new in it
	Name               string   `json:"name,omitempty"`
	Phase              string   `json:"phase,omitempty"`
	Seconds            int      `json:"seconds,omitempty"`   // of a pause
	File               int      `json:"file,omitempty"`      // on progress: which file of the item
	FileCount          int      `json:"fileCount,omitempty"` // on progress: of how many
	RelativeFolder     string   `json:"relativeFolder,omitempty"`
	IssueDate          string   `json:"issueDate,omitempty"`
	Filename           string   `json:"filename,omitempty"`
	RelativeStagedPath string   `json:"relativeStagedPath,omitempty"`
	Bytes              int64    `json:"bytes,omitempty"`
	SHA256             string   `json:"sha256,omitempty"`
	FinalURLHost       string   `json:"finalUrlHost,omitempty"`
	ContentType        string   `json:"contentType,omitempty"`
	OK                 bool     `json:"ok,omitempty"`
	Files              []string `json:"files,omitempty"`
	Error              string   `json:"error,omitempty"`
	ErrorKind          string   `json:"errorKind,omitempty"`
	Stopped            bool     `json:"stopped,omitempty"`
}

type Health struct {
	Status               string `json:"status"`
	Protocol             int    `json:"protocol"`
	BrowserAvailable     bool   `json:"browserAvailable"`
	InteractiveAvailable bool   `json:"interactiveAvailable"`
	SpoolMaxBytes        int64  `json:"spoolMaxBytes,omitempty"`
}

type Issue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

type RuleValidation struct {
	Valid  bool    `json:"valid"`
	Issues []Issue `json:"issues"`
}

type LoginRequest struct {
	Profile  string `json:"profile"`
	StartURL string `json:"startUrl"`
	Rule     Rule   `json:"rule"`
}

// LoginSession is an open interactive sign-in. Path is always /v1/interactive/<ID>/.
type LoginSession struct {
	ID        string    `json:"id"`
	Path      string    `json:"path"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// Login states.
const (
	LoginWaiting   = "waiting"
	LoginConnected = "connected"
	LoginExpired   = "expired"
	LoginFailed    = "failed"
)

type LoginStatus struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}
