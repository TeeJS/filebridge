package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/pathguard"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

type ruleRecord struct {
	View       model.SiteRule
	Definition browserworker.Rule
	Hash       string
}
type webItem struct {
	ID, Name, Collection, Folder, IssueDate string
	CollectionID                            string
}

// webCollectionKind records the collections of a site whose items have all been fetched,
// so that later runs need not open their pages.
const webCollectionKind = "web_collection"
type webPlan struct {
	Rule                                  browserworker.Rule
	RuleHash, Scope, Destination, Profile string
	Draft                                 model.JobDraft
	RunDate, IssueDate                    string
	Items                                 []webItem
	Limits                                browserworker.Limits
}
type webSeen struct {
	ItemID, IssuePeriod, RuleHash string
	RunID                         string
	CollectionID                  string `json:",omitempty"`
	Files                       []model.FileOutcome
	CompletedAt                   time.Time
}

var ruleID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)

func (e *Engine) workerHealth(ctx context.Context) (browserworker.Health, error) {
	if e.Options.Worker == nil {
		return browserworker.Health{}, fail("unavailable", "Configure the private browser worker and its spool before using web jobs.")
	}
	e.workerMu.Lock()
	defer e.workerMu.Unlock()
	if time.Now().Before(e.workerHealthUntil) {
		return e.workerHealthValue, e.workerHealthError
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	e.workerHealthValue, e.workerHealthError = e.Options.Worker.Health(bounded)
	e.workerHealthUntil = time.Now().Add(5 * time.Second)
	if ctx.Err() != nil {
		e.workerHealthUntil = time.Time{}
	}
	return e.workerHealthValue, e.workerHealthError
}
func (e *Engine) SaveRule(ctx context.Context, p auth.Principal, id string, definition json.RawMessage) (model.SiteRule, error) {
	if err := e.admin(ctx, p); err != nil {
		return model.SiteRule{}, err
	}
	if !ruleID.MatchString(id) || id == "google" || id == oneDriveID {
		return model.SiteRule{}, validation(map[string]string{"definition.id": "Use a unique lower-case site rule ID of 2 to 40 characters."})
	}
	var rule browserworker.Rule
	decoder := json.NewDecoder(bytes.NewReader(definition))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&rule) != nil || decoder.Decode(new(any)) != io.EOF || rule.ID != id {
		return model.SiteRule{}, validation(map[string]string{"definition": "Use one documented declarative rule object with the matching ID."})
	}
	// 2.0 rules, and patterns written on Windows, separate folders with a backslash.
	rule.PathPattern = strings.ReplaceAll(rule.PathPattern, `\`, "/")
	if e.Options.Worker == nil {
		return model.SiteRule{}, fail("unavailable", "The browser worker is not configured.")
	}
	checked, err := e.Options.Worker.ValidateRule(ctx, rule)
	if err != nil {
		return model.SiteRule{}, workerFailure(err)
	}
	if !checked.Valid {
		fields := map[string]string{}
		for _, issue := range checked.Issues {
			fields["definition."+issue.Path] = "The browser worker rejected this rule field."
		}
		return model.SiteRule{}, validation(fields)
	}
	view := model.SiteRule{ID: id, Name: rule.Name, Hosts: uniqueHosts(rule.Hosts, rule.Auth.Hosts, rule.DownloadHosts), Valid: true}
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		current, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if current.Role != "admin" {
			return auth.ErrForbidden
		}
		leases, err := tx.Scan(ctx, store.Query{Kind: "web_login", JobID: id, State: "active", Limit: 100})
		if err != nil {
			return err
		}
		for _, row := range leases.Items {
			lease, err := store.Decode[webLogin](row)
			if err != nil {
				return err
			}
			if time.Now().Before(lease.ExpiresAt) {
				return fail("revision_conflict", "Close this site's sign-in session before editing its rule.")
			}
		}
		old, err := tx.Get(ctx, "rule", id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		next, err := store.Encode("rule", id, ruleRecord{View: view, Definition: rule, Hash: inputHash(rule)})
		if err != nil {
			return err
		}
		next.State = "valid"
		if _, err = tx.Put(ctx, next, old.Version); err != nil {
			return err
		}
		if _, err = tx.Get(ctx, "account", id); errors.Is(err, store.ErrNotFound) {
			account, err := store.Encode("account", id, struct{ View model.Account }{model.Account{ID: id, Provider: "web", Label: rule.Name, State: "disconnected"}})
			if err != nil {
				return err
			}
			account.State = "disconnected"
			_, err = tx.Put(ctx, account, 0)
			return err
		}
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "settings"})
	}
	return view, err
}
func (e *Engine) webRule(ctx context.Context, id string) (ruleRecord, error) {
	row, err := e.State.Get(ctx, "rule", id)
	if err != nil {
		return ruleRecord{}, err
	}
	value, err := store.Decode[ruleRecord](row)
	if err != nil {
		return value, err
	}
	if row.State != "valid" || !value.View.Valid || value.Hash == "" || value.Hash != inputHash(value.Definition) {
		return value, fail("unavailable", "The site rule is invalid; review it in Settings.")
	}
	return value, nil
}
func ruleCurrent(ctx context.Context, tx *store.Tx, id, hash string) error {
	if id == "" {
		return nil
	}
	row, err := tx.Get(ctx, "rule", id)
	if err != nil {
		return err
	}
	value, err := store.Decode[ruleRecord](row)
	if err != nil {
		return err
	}
	if row.State != "valid" || value.Hash != hash || value.Hash != inputHash(value.Definition) {
		return fail("stale_proposal", "The site rule changed; create a fresh preview.")
	}
	return nil
}
func uniqueHosts(groups ...[]string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, group := range groups {
		for _, host := range group {
			host = strings.ToLower(host)
			if !seen[host] {
				out = append(out, host)
				seen[host] = true
			}
		}
	}
	return out
}
// permittedHosts is sent for older workers, which still read it. Current workers ignore
// it: they may go anywhere public and never into the local network.
func permittedHosts(rule browserworker.Rule) browserworker.AllowedHosts {
	return browserworker.AllowedHosts{Navigate: uniqueHosts(rule.Hosts, rule.Auth.Hosts), Download: uniqueHosts(rule.DownloadHosts)}
}
func webScope(jobID string, draft model.JobDraft, rule browserworker.Rule) string {
	// Retain old ledgers. Only an owner change to source/path/filter/explicit
	// period creates a distinct context; fixing a selector preserves seen items.
	siteName := ""
	if strings.Contains(rule.PathPattern, "{site}") {
		siteName = rule.Name
	}
	return model.RequestKey(jobID, inputHash(struct {
		Source, Root, Path, Period, Rule, Pattern, SiteName string
		Include, Exclude                                    []string
	}{Source: draft.SourceURL, Root: draft.DestinationRootID, Path: draft.RelativeDestination, Period: draft.IssueMonth, Rule: rule.ID, Pattern: rule.PathPattern, SiteName: siteName, Include: draft.Include, Exclude: draft.Exclude}))
}
func (e *Engine) webTask(plan webPlan, kind string, ids, seen []string) browserworker.Task {
	return browserworker.Task{Protocol: 1, TaskID: model.ID(), Kind: kind, Profile: plan.Profile, StartURL: plan.Draft.SourceURL, Rule: plan.Rule, AllowedHosts: permittedHosts(plan.Rule), SeenItemIDs: seen, ItemIDs: ids, MaxItems: plan.Draft.Web.ItemLimit(), RunDate: plan.RunDate, IssueDate: plan.IssueDate, Limits: plan.Limits}
}
func (e *Engine) previewWeb(ctx context.Context, jobID string, draft model.JobDraft, runDate time.Time) (drive.Plan, *webPlan, error) {
	common := drive.Plan{Actions: []model.PreviewAction{}, Copies: []drive.Copy{}, Errors: []drive.Note{}, Skips: []drive.Note{}}
	rule, err := e.webRule(ctx, draft.Web.RuleID)
	if err != nil {
		return common, nil, err
	}
	// The start page picks the rule; it is not a limit on where the browser goes or
	// where files come from (the worker only refuses local network addresses).
	u, _ := url.Parse(draft.SourceURL)
	if !model.HostAllowed(u.Hostname(), rule.Definition.Hosts) {
		return common, nil, validation(map[string]string{"sourceUrl": "The start page must be on the site rule's site (its \"hosts\")."})
	}
	common.Destination, err = draft.ResolveDestination(runDate)
	if err != nil {
		return common, nil, err
	}
	// The fetched-item history goes by the job as saved. Choosing or editing a pattern
	// group therefore never starts it over, which would download everything again.
	scope := webScope(jobID, draft, rule.Definition)
	if draft, err = withFilterGroups(ctx, e.State, draft); err != nil {
		return common, nil, err
	}
	plan := &webPlan{Rule: rule.Definition, RuleHash: rule.Hash, Scope: scope, Destination: common.Destination, Profile: "p-" + model.RequestKey(e.InstanceID, rule.View.ID)[:32], Draft: draft, RunDate: runDate.Format("2006-01-02"), Items: []webItem{}}
	if draft.IssueMonth != "" {
		plan.IssueDate = draft.IssueMonth + "-01"
	}
	if draft.Web.ItemLimit() == 0 {
		return common, plan, nil
	}
	health, err := e.workerHealth(ctx)
	if err != nil {
		return common, nil, workerFailure(err)
	}
	if !health.BrowserAvailable {
		return common, nil, fail("unavailable", "Chromium is not available in the browser worker.")
	}
	maxBytes := e.Options.WebMaxFileBytes
	if health.SpoolMaxBytes > 0 && health.SpoolMaxBytes < maxBytes {
		maxBytes = health.SpoolMaxBytes
	}
	plan.Limits = browserworker.Limits{DownloadStartMs: 120000, ItemMaxMs: 6 * 60 * 60 * 1000, MaxFileBytes: maxBytes, ItemDelayMs: 1500}
	if draft.Web.DelaySeconds != nil {
		delay := int64(*draft.Web.DelaySeconds) * 1000
		plan.Limits.ItemDelayMs, plan.Limits.FileDelayMs = delay, delay
		plan.Limits.RandomDelay = draft.Web.RandomDelay
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "web_seen", JobID: plan.Scope, State: "complete", Limit: 10000})
	if err != nil {
		return common, nil, err
	}
	if rows.Total > len(rows.Items) {
		return common, nil, fail("unavailable", "The retained seen index exceeds this worker protocol limit; no entries were removed.")
	}
	seen := []string{}
	for _, row := range rows.Items {
		entry, err := store.Decode[webSeen](row)
		if err != nil {
			return common, nil, err
		}
		seen = append(seen, entry.ItemID)
	}
	seenJSON, _ := json.Marshal(seen)
	if len(seenJSON) > 512<<10 {
		return common, nil, fail("unavailable", "The retained seen index exceeds this worker request limit; no entries were removed.")
	}
	task := e.webTask(*plan, browserworker.KindPreview, nil, seen)
	if draft.Web.MaxCollections != nil && rule.Definition.Listing.CollectionSelector != "" {
		task.MaxCollections = *draft.Web.MaxCollections
		if task.DoneCollectionIDs, err = e.doneCollections(ctx, plan.Scope); err != nil {
			return common, nil, err
		}
	}
	if len(rule.Definition.Listing.CollectionNumbers) > 0 {
		if task.OwnedCollections, _, err = ownedCollections(ctx, e.State, plan.Scope); err != nil {
			return common, nil, err
		}
	}
	done := []string{}
	defer e.cleanupWebTask(task.TaskID)
	// The worker opens each new item's page in turn and reports it when done, so
	// after n reports it is checking item n+1. How many are new is not known ahead.
	checked, limit := 0, ""
	if draft.Web.MaxItems != nil {
		limit = fmt.Sprintf(" (up to %d)", *draft.Web.MaxItems)
	}
	itemChecked := func(name string) {
		checked++
		e.previewStep(jobID, func(view *model.PreviewActivity) {
			view.Done = checked
			view.Phase = fmt.Sprintf("Checked %d new %s%s", checked, plural(checked, "item"), limit)
			if name != "" {
				view.Detail = name
			}
		})
	}
	end, err := e.Options.Worker.RunTask(ctx, task, func(event browserworker.Event) error {
		switch event.Type {
		case browserworker.EventPhase:
			if checked > 0 {
				return nil // "Checked 3 new items" says more than that it pauses in between
			}
			e.previewStep(jobID, func(view *model.PreviewActivity) { view.Phase, view.Detail = webPhase(event.Phase), "" })
		case browserworker.EventCollection:
			if event.Done {
				done = append(done, event.CollectionID)
			}
			e.previewStep(jobID, func(view *model.PreviewActivity) { view.Detail = event.Collection })
		case browserworker.EventItem:
			itemChecked(event.Name)
			folder, err := resolvedWebFolder(*plan, event)
			if err != nil {
				common.Errors = append(common.Errors, drive.Note{Path: event.RelativeFolder, Code: "item_folder", Message: "This item could not map to the configured folder rule; it was excluded."})
				return nil
			}
			plan.Items = append(plan.Items, webItem{ID: event.ItemID, Name: event.Name, Collection: event.Collection, Folder: folder, IssueDate: event.IssueDate, CollectionID: event.CollectionID})
		case browserworker.EventItemDone:
			if !event.OK {
				itemChecked("")
				common.Errors = append(common.Errors, drive.Note{Code: "web_item", Message: workerReason(event, "A listed item could not be previewed.")})
			}
		}
		return nil
	})
	if err != nil {
		return common, nil, workerFailure(err)
	}
	if !end.OK {
		if end.ErrorKind == browserworker.EndNeedsLogin {
			e.webAccount(ctx, rule.View.ID, rule.View.Name, "needs_login")
			return common, nil, fail("needs_login", "Sign in to this site from Accounts.")
		}
		return common, nil, fail("unavailable", "The browser worker could not complete this preview: "+taskStopped(end, nil)+" No files were downloaded.")
	}
	if err = e.saveDoneCollections(ctx, plan.Scope, done); err != nil {
		return common, nil, err
	}
	// Group conflicts before authorizing either item, including ancestor folders.
	bad := map[int]bool{}
	type prefixGroup struct {
		text     string
		indices  []int
		conflict bool
	}
	prefixes := map[string]prefixGroup{}
	for i, item := range plan.Items {
		parts := strings.Split(item.Folder, "/")
		for n := range parts {
			prefix := strings.Join(parts[:n+1], "/")
			key := pathguard.CollisionKey(prefix)
			group, ok := prefixes[key]
			if !ok {
				group.text = prefix
			}
			group.conflict = group.conflict || group.text != prefix
			group.indices = append(group.indices, i)
			prefixes[key] = group
		}
	}
	for _, group := range prefixes {
		if group.conflict {
			for _, i := range group.indices {
				bad[i] = true
			}
		}
	}
	keys := make([]string, len(plan.Items)) // computed once: a first run may have thousands
	for i, item := range plan.Items {
		keys[i] = pathguard.CollisionKey(item.Folder)
	}
	for i, ak := range keys {
		for j := i + 1; j < len(keys); j++ {
			bk := keys[j]
			if ak == bk || strings.HasPrefix(ak, bk+"/") || strings.HasPrefix(bk, ak+"/") {
				bad[i], bad[j] = true, true
			}
		}
	}
	items := []webItem{}
	for i, item := range plan.Items {
		if bad[i] {
			common.Errors = append(common.Errors, drive.Note{Path: item.Folder, Code: "name_conflict", Message: "Two source items map to overlapping portable folders; both were excluded."})
			continue
		}
		items = append(items, item)
		common.Actions = append(common.Actions, model.PreviewAction{RelativePath: path.Join(common.Destination, item.Folder), Action: "download", Reason: "Previewed item; filenames and byte totals become known after staging. Differing existing files are preserved."})
	}
	plan.Items = items
	if err = e.webAccount(ctx, rule.View.ID, rule.View.Name, "connected"); err != nil {
		return common, nil, err
	}
	return common, plan, nil
}

// doneCollections lists the collections of a web job whose items have all been fetched.
func (e *Engine) doneCollections(ctx context.Context, scope string) ([]string, error) {
	rows, err := e.State.Scan(ctx, store.Query{Kind: webCollectionKind, JobID: scope, Limit: 10000})
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, row := range rows.Items {
		id, err := store.Decode[string](row)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

func (e *Engine) saveDoneCollections(ctx context.Context, scope string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return e.State.Update(ctx, func(tx *store.Tx) error {
		for _, id := range ids {
			key := model.RequestKey(scope, id)
			if _, err := tx.Get(ctx, webCollectionKind, key); !errors.Is(err, store.ErrNotFound) {
				if err != nil {
					return err
				}
				continue
			}
			row, err := store.Encode(webCollectionKind, key, id)
			if err != nil {
				return err
			}
			row.JobID = scope
			if _, err = tx.Put(ctx, row, 0); err != nil {
				return err
			}
		}
		return nil
	})
}

// reopenCollections lets the next runs look into every collection again. Forgetting an
// item calls it, because a finished collection may then hold something new.
func reopenCollections(ctx context.Context, tx *store.Tx, scope string) error {
	rows, err := tx.Scan(ctx, store.Query{Kind: webCollectionKind, JobID: scope, Limit: 100000})
	if err != nil {
		return err
	}
	for _, row := range rows.Items {
		if err = tx.Delete(ctx, row.Kind, row.ID, row.Version); err != nil {
			return err
		}
	}
	return nil
}
func (e *Engine) claimWebPreview(ctx context.Context, p auth.Principal, jobID, scope string) error {
	return e.State.Update(ctx, func(tx *store.Tx) error {
		current, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if !current.Can(scope, jobID) {
			return auth.ErrForbidden
		}
		row, err := tx.Get(ctx, "web_preview_gate", jobID)
		var prior struct{ At time.Time }
		if err == nil {
			prior, err = store.Decode[struct{ At time.Time }](row)
			if err != nil {
				return err
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		now := time.Now().UTC()
		if current.Role != "admin" && current.Role != "system" && now.Before(prior.At.Add(15*time.Minute)) {
			return previewBusy("This web job was previewed recently. Wait fifteen minutes or use the owner interface.")
		}
		next, err := store.Encode("web_preview_gate", jobID, struct{ At time.Time }{now})
		if err != nil {
			return err
		}
		next.JobID = jobID
		_, err = tx.Put(ctx, next, row.Version)
		return err
	})
}

func workerFailure(err error) error {
	if err == nil {
		return nil
	}
	var service *Error
	if errors.As(err, &service) {
		return err
	}
	if browserworker.KindOf(err) == browserworker.KindBusy {
		return previewBusy("The site's browser profile is busy with a sign-in or another task; retry shortly.")
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fail("unavailable", "The private browser worker could not complete the request. Check its status and retry.")
}
func (e *Engine) cleanupWebTask(id string) {
	if e.Options.Worker == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = e.Options.Worker.DeleteTask(ctx, id)
}
func (e *Engine) webAccount(ctx context.Context, id, name, state string) error {
	changed := false
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := tx.Get(ctx, "account", id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		var account struct{ View model.Account }
		if err == nil {
			account, err = store.Decode[struct{ View model.Account }](row)
			if err != nil {
				return err
			}
			if account.View.State == state {
				return nil
			}
		}
		now := time.Now().UTC()
		account.View = model.Account{ID: id, Provider: "web", Label: name, State: state, LastCheckedAt: &now}
		if state == "needs_login" {
			account.View.Message = "Sign in again from Accounts."
		}
		next, err := store.Encode("account", id, account)
		if err != nil {
			return err
		}
		next.State = state
		_, err = tx.Put(ctx, next, row.Version)
		changed = err == nil
		if err == nil && state == "needs_login" {
			return e.enqueueNotification(ctx, tx, notificationEvent{ID: model.ID(), Kind: "sign_in_required", AccountID: id, Message: "A web account needs sign-in. Check Accounts."})
		}
		return err
	})
	if err == nil && changed {
		e.Events.Publish(events.Change{Kind: "account", ID: id})
	}
	return err
}
