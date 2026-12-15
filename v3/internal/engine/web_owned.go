package engine

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// webOwnedKind holds the numbers of the collections (drops) that the owner already has
// from elsewhere, in one record for each job configuration.
const webOwnedKind = "web_owned"

var leadingDigits = regexp.MustCompile(`^[0-9]{1,9}`)
var collectionNumberPattern = regexp.MustCompile(`^#?[A-Z]{0,3}(0|[1-9][0-9]{0,8})$`)

// collectionNumber reads a collection's number from its path, exactly as the worker does.
func collectionNumber(numbers []browserworker.CollectionNumber, collectionID string) string {
	for _, number := range numbers {
		rest, found := strings.CutPrefix(collectionID, number.Prefix)
		if digits := leadingDigits.FindString(rest); found && digits != "" {
			value, _ := strconv.Atoi(digits)
			return number.Label + strconv.Itoa(value)
		}
	}
	return ""
}

// ownedFolder matches a folder name against the part of a rule's first folder that leads
// up to {number}. What follows the number is the owner's business.
func ownedFolder(pattern string) (*regexp.Regexp, bool) {
	first, _, _ := strings.Cut(pattern, "/")
	lead, _, found := strings.Cut(first, "{number}")
	if !found || strings.Contains(lead, "{") {
		return nil, false
	}
	return regexp.MustCompile(`^` + regexp.QuoteMeta(lead) + `\s*(#?)\s*([A-Za-z]{0,3})0*([0-9]{1,9})(?:[^0-9]|$)`), true
}

func ownedCollections(ctx context.Context, from recordGetter, scope string) ([]string, int64, error) {
	row, err := from.Get(ctx, webOwnedKind, scope)
	if errors.Is(err, store.ErrNotFound) {
		return []string{}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	numbers, err := store.Decode[[]string](row)
	return numbers, row.Version, err
}

// ListOwnedCollections reads the names of the folders in a web job's destination and
// offers those that carry a collection's number. It opens no site and changes nothing.
func (e *Engine) ListOwnedCollections(ctx context.Context, p auth.Principal, jobID string) (model.OwnedCollections, error) {
	var view model.OwnedCollections
	if err := e.admin(ctx, p); err != nil {
		return view, err
	}
	job, scope, err := webSeenContext(ctx, e.State, jobID)
	if err != nil {
		return view, err
	}
	rule, err := e.webRule(ctx, job.View.Web.RuleID)
	if err != nil {
		return view, err
	}
	match, ok := ownedFolder(rule.Definition.PathPattern)
	if !ok || len(rule.Definition.Listing.CollectionNumbers) == 0 {
		return view, fail("validation", "This site's rule does not put a drop number in the folder name, so folders cannot be matched to drops.")
	}
	owned, _, err := ownedCollections(ctx, e.State, scope)
	if err != nil {
		return view, err
	}
	view = model.OwnedCollections{JobID: jobID, JobRevision: job.View.Revision, Scope: scope, Items: []model.OwnedCollection{}}
	root, _, _, err := e.rootWithBinding(job.View.DestinationRootID, nil)
	if err != nil {
		return view, err
	}
	destination, err := job.View.ResolveDestination(time.Now())
	if err != nil {
		return view, err
	}
	seen, err := e.State.Scan(ctx, store.Query{Kind: "web_seen", JobID: scope, State: "complete", Limit: maxSeenItems})
	if err != nil {
		return view, err
	}
	filling := map[string]bool{}
	for _, row := range seen.Items {
		item, err := store.Decode[webSeen](row)
		if err != nil {
			return view, err
		}
		filling[collectionNumber(rule.Definition.Listing.CollectionNumbers, item.CollectionID)] = true
	}
	found := map[string]bool{}
	directory, err := openFolder(root, destination)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return view, err
	}
	if err == nil {
		defer directory.Close()
		entries, err := directory.ReadDir(-1)
		if err != nil {
			return view, fail("unavailable", "This folder could not be read. Check its permissions on the server.")
		}
		labels := map[string]bool{}
		for _, number := range rule.Definition.Listing.CollectionNumbers {
			labels[number.Label] = true
		}
		for _, entry := range entries {
			parts := match.FindStringSubmatch(entry.Name())
			if !entry.IsDir() || parts == nil || !labels[parts[1]+strings.ToUpper(parts[2])] {
				if entry.IsDir() {
					view.Unmatched = append(view.Unmatched, entry.Name())
				}
				continue
			}
			number := parts[1] + strings.ToUpper(parts[2]) + parts[3]
			found[number] = true
			view.Items = append(view.Items, model.OwnedCollection{Number: number, Folder: entry.Name(), Empty: emptyFolder(root, path.Join(destination, entry.Name())), Owned: slices.Contains(owned, number), Filling: filling[number]})
		}
	}
	// One that was remembered earlier stays in the list even if its folder is gone.
	for _, number := range owned {
		if !found[number] {
			view.Items = append(view.Items, model.OwnedCollection{Number: number, Owned: true})
		}
	}
	sort.Strings(view.Unmatched)
	sort.SliceStable(view.Items, func(i, j int) bool {
		a, b := view.Items[i].Number, view.Items[j].Number
		al, bl := strings.TrimRight(a, "0123456789"), strings.TrimRight(b, "0123456789")
		if al != bl {
			return al < bl
		}
		an, _ := strconv.Atoi(a[len(al):])
		bn, _ := strconv.Atoi(b[len(bl):])
		return an < bn
	})
	return view, nil
}

func emptyFolder(root *os.Root, name string) bool {
	directory, err := root.Open(name)
	if err != nil {
		return false
	}
	defer directory.Close()
	_, err = directory.ReadDir(1)
	return errors.Is(err, io.EOF)
}

// SaveOwnedCollections replaces the list of collections that a job leaves alone.
func (e *Engine) SaveOwnedCollections(ctx context.Context, p auth.Principal, jobID string, input model.OwnedCollectionsInput) (model.OwnedCollectionsSaved, error) {
	var view model.OwnedCollectionsSaved
	if err := e.admin(ctx, p); err != nil {
		return view, err
	}
	numbers := []string{}
	for _, number := range input.Numbers {
		if !collectionNumberPattern.MatchString(number) {
			return view, fail("validation", "A drop number in the list is not valid.")
		}
		if !slices.Contains(numbers, number) {
			numbers = append(numbers, number)
		}
	}
	if len(numbers) > maxSeenItems {
		return view, fail("validation", "The list holds too many drops.")
	}
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		if _, err := e.Auth.RevalidateTx(ctx, tx, p); err != nil {
			return err
		}
		job, scope, err := webSeenContext(ctx, tx, jobID)
		if err != nil {
			return err
		}
		if job.View.Revision != input.ExpectedRevision || scope != input.Scope {
			return store.ErrConflict
		}
		if err = noActiveRuns(ctx, tx, jobID, "Cancel or finish active work before changing which drops are skipped."); err != nil {
			return err
		}
		_, version, err := ownedCollections(ctx, tx, scope)
		if err != nil {
			return err
		}
		row, err := store.Encode(webOwnedKind, scope, numbers)
		if err != nil {
			return err
		}
		row.JobID = scope
		if _, err = tx.Put(ctx, row, version); err != nil {
			return err
		}
		view.Owned = len(numbers)
		view.StalePreviews, err = staleWebPreviews(ctx, tx, jobID)
		return err
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "job", ID: jobID, JobID: jobID})
	}
	return view, err
}
