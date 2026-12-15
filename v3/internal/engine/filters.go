package engine

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

const filtersKind, filtersID = "filter_groups", "main"

type filterGroups struct{ Groups []model.FilterGroup }

// defaultFilterGroups are the groups FileBridge 2.0 started with. They are offered
// until the owner saves or removes one; from then on the saved list is the whole list.
func defaultFilterGroups() []model.FilterGroup {
	return []model.FilterGroup{
		{ID: "images", Name: "Common image files", Patterns: []string{"*.jpg", "*.jpeg", "*.png", "*.gif", "*.bmp", "*.tif", "*.tiff", "*.webp", "*.heic", "*.raw", "*.cr2", "*.nef"}},
		{ID: "audio", Name: "Common audio files", Patterns: []string{"*.mp3", "*.wav", "*.flac", "*.aac", "*.ogg", "*.m4a", "*.wma"}},
		{ID: "video", Name: "Common video files", Patterns: []string{"*.mp4", "*.mkv", "*.avi", "*.mov", "*.wmv", "*.m4v", "*.webm"}},
		{ID: "documents", Name: "Common document files", Patterns: []string{"*.doc", "*.docx", "*.xls", "*.xlsx", "*.ppt", "*.pptx", "*.pdf", "*.txt", "*.rtf", "*.odt", "*.csv"}},
		{ID: "web", Name: "Web files", Patterns: []string{"*.html", "*.htm", "*.css", "*.js", "*.json", "*.xml"}},
		{ID: "executables", Name: "Executable files", Patterns: []string{"*.exe", "*.dll", "*.msi", "*.bat", "*.cmd", "*.com"}},
		{ID: "temporary", Name: "Temporary files", Patterns: []string{"*.tmp", "*.temp", "~*", "*.bak", "thumbs.db", "desktop.ini"}},
	}
}

func readFilterGroups(ctx context.Context, from recordGetter) ([]model.FilterGroup, int64, error) {
	row, err := from.Get(ctx, filtersKind, filtersID)
	if errors.Is(err, store.ErrNotFound) {
		return defaultFilterGroups(), 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	saved, err := store.Decode[filterGroups](row)
	if saved.Groups == nil {
		saved.Groups = []model.FilterGroup{}
	}
	return saved.Groups, row.Version, err
}

func writeFilterGroups(ctx context.Context, tx *store.Tx, groups []model.FilterGroup, version int64) error {
	sort.SliceStable(groups, func(i, j int) bool { return strings.ToLower(groups[i].Name) < strings.ToLower(groups[j].Name) })
	row, err := store.Encode(filtersKind, filtersID, filterGroups{Groups: groups})
	if err != nil {
		return err
	}
	_, err = tx.Put(ctx, row, version)
	return err
}

func (e *Engine) FilterGroups(ctx context.Context, p auth.Principal) ([]model.FilterGroup, error) {
	if err := e.requireList(ctx, p, "jobs:read", ""); err != nil {
		return nil, err
	}
	groups, _, err := readFilterGroups(ctx, e.State)
	return groups, err
}

type FilterGroupInput struct {
	Name     string   `json:"name"`
	Patterns []string `json:"patterns"`
}

func (input FilterGroupInput) clean() (FilterGroupInput, error) {
	fields := map[string]string{}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 80 {
		fields["name"] = "Enter a name of at most 80 characters."
	}
	patterns := []string{}
	for _, pattern := range input.Patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern != "" && !slices.Contains(patterns, pattern) {
			patterns = append(patterns, pattern)
		}
	}
	// A group without patterns would silently mean "everything" in an include list.
	if len(patterns) == 0 || len(patterns) > 500 {
		fields["patterns"] = "Enter 1 to 500 patterns, one per line, for example *.zip."
	}
	for _, pattern := range patterns {
		if len(pattern) > 200 {
			fields["patterns"] = "Each pattern can have at most 200 characters."
		}
	}
	input.Patterns = patterns
	if len(fields) > 0 {
		return input, validation(fields)
	}
	return input, nil
}

// SaveFilterGroup changes one group, or adds one when id is empty. Jobs refer to groups,
// so every job using it follows the change from its next preview on.
func (e *Engine) SaveFilterGroup(ctx context.Context, p auth.Principal, id string, input FilterGroupInput) (model.FilterGroup, error) {
	var out model.FilterGroup
	if err := e.admin(ctx, p); err != nil {
		return out, err
	}
	input, err := input.clean()
	if err != nil {
		return out, err
	}
	err = e.updateFilterGroups(ctx, p, func(_ *store.Tx, groups []model.FilterGroup) ([]model.FilterGroup, error) {
		out = model.FilterGroup{ID: id, Name: input.Name, Patterns: input.Patterns}
		at := -1
		for i, group := range groups {
			if group.ID == id {
				at = i
			} else if strings.EqualFold(group.Name, input.Name) {
				return nil, validation(map[string]string{"name": "Another group already has this name."})
			}
		}
		switch {
		case id == "":
			if len(groups) >= 200 {
				return nil, fail("validation", "There are already 200 groups; remove one first.")
			}
			out.ID = model.ID()
			return append(groups, out), nil
		case at < 0:
			return nil, store.ErrNotFound
		}
		groups[at] = out
		return groups, nil
	})
	return out, err
}

// DeleteFilterGroup refuses while a job uses the group: dropping it silently would
// change what that job downloads.
func (e *Engine) DeleteFilterGroup(ctx context.Context, p auth.Principal, id string) error {
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	return e.updateFilterGroups(ctx, p, func(tx *store.Tx, groups []model.FilterGroup) ([]model.FilterGroup, error) {
		at := slices.IndexFunc(groups, func(group model.FilterGroup) bool { return group.ID == id })
		if at < 0 {
			return nil, store.ErrNotFound
		}
		jobs, err := tx.Scan(ctx, store.Query{Kind: "job", ExcludeStates: []string{"deleted"}, Limit: 100000})
		if err != nil {
			return nil, err
		}
		users := []string{}
		for _, row := range jobs.Items {
			job, err := store.Decode[jobRecord](row)
			if err != nil {
				return nil, err
			}
			if slices.Contains(job.View.IncludeGroups, id) || slices.Contains(job.View.ExcludeGroups, id) {
				users = append(users, job.View.Name)
			}
		}
		if len(users) > 0 {
			sort.Strings(users)
			return nil, fail("revision_conflict", "This group is used by "+strings.Join(users, ", ")+". Take it out of there first.")
		}
		return slices.Delete(groups, at, at+1), nil
	})
}

func (e *Engine) updateFilterGroups(ctx context.Context, p auth.Principal, change func(*store.Tx, []model.FilterGroup) ([]model.FilterGroup, error)) error {
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		owner, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if owner.Role != "admin" {
			return auth.ErrForbidden
		}
		groups, version, err := readFilterGroups(ctx, tx)
		if err != nil {
			return err
		}
		if groups, err = change(tx, groups); err != nil {
			return err
		}
		return writeFilterGroups(ctx, tx, groups, version)
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "settings"})
	}
	return err
}

// withFilterGroups adds the patterns of a job's groups to its own, for planning only.
// The job and its previews keep the references, so a job is never changed by this.
func withFilterGroups(ctx context.Context, from recordGetter, draft model.JobDraft) (model.JobDraft, error) {
	if len(draft.IncludeGroups) == 0 && len(draft.ExcludeGroups) == 0 {
		return draft, nil
	}
	groups, _, err := readFilterGroups(ctx, from)
	if err != nil {
		return draft, err
	}
	patterns := map[string][]string{}
	for _, group := range groups {
		patterns[group.ID] = group.Patterns
	}
	merge := func(own, ids []string, field string) ([]string, error) {
		out := slices.Clone(own)
		for _, id := range ids {
			list, found := patterns[id]
			if !found {
				return nil, validation(map[string]string{field: "A selected pattern group no longer exists. Choose the groups again."})
			}
			out = append(out, list...)
		}
		return out, nil
	}
	if draft.Include, err = merge(draft.Include, draft.IncludeGroups, "includeGroups"); err != nil {
		return draft, err
	}
	draft.Exclude, err = merge(draft.Exclude, draft.ExcludeGroups, "excludeGroups")
	return draft, err
}
