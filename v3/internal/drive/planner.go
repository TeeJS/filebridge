package drive

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/pathguard"
	"github.com/TeeJS/filebridge/v3/internal/quickxor"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

type Copy struct {
	RelativePath string               `json:"relativePath"`
	File         File                 `json:"file"`
	Destination  transfer.Destination `json:"destination"`
	Reason       string               `json:"reason"`
}
type Note struct {
	Path    string   `json:"path"`
	Code    string   `json:"code"`
	Message string   `json:"message"`
	IDs     []string `json:"ids,omitempty"`
}
type Plan struct {
	RootName, Destination string
	Copies                []Copy
	Actions               []model.PreviewAction
	Unchanged, Filtered   int
	Skips, Errors         []Note
}

// Fold deliberately uses Unicode case folding after NFC on every platform. This
// also blocks canonically equivalent names before an SMB client can collapse them.
func Fold(value string) string { return pathguard.CollisionKey(value) }

func PlanDrive(ctx context.Context, source Source, root *os.Root, job model.JobDraft, folderID, resourceKey string, runDate time.Time) (Plan, error) {
	p := Plan{Copies: []Copy{}, Actions: []model.PreviewAction{}, Skips: []Note{}, Errors: []Note{}}
	item, err := source.Metadata(ctx, folderID, resourceKey)
	if err != nil {
		return p, err
	}
	p.RootName = pathguard.DriveName(item.Name)
	visited := map[string]bool{}
	for hop := 0; item.MIME == ShortcutMIME; hop++ {
		if hop >= 3 || visited[item.ID] {
			return p, errors.New("Drive root shortcut has a loop or exceeds three hops")
		}
		visited[item.ID] = true
		item, err = source.Metadata(ctx, item.Shortcut.TargetID, item.Shortcut.TargetResourceKey)
		if err != nil {
			return p, err
		}
	}
	if item.MIME != FolderMIME {
		return p, errors.New("Drive link points at a file, not a folder")
	}
	p.Destination, err = job.ResolveDestination(runDate)
	if err != nil {
		return p, err
	}
	if job.SubfolderFromSource {
		p.Destination = path.Join(p.Destination, p.RootName)
	}
	if err = pathguard.Relative(p.Destination); err != nil {
		return p, err
	}
	include, exclude := compileGlobs(job.Include), compileGlobs(job.Exclude)
	existingName := nameResolver(root)
	total, folders, files := 0, 0, 0
	report := progressFrom(ctx)
	var walk func(File, string, map[string]bool, int) error
	walk = func(folder File, relative string, branch map[string]bool, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > 100 || branch[folder.ID] {
			p.Errors = append(p.Errors, Note{Path: relative, Code: "loop", Message: "Folder nesting loops or exceeds 100 levels."})
			return nil
		}
		branch[folder.ID] = true
		defer delete(branch, folder.ID)
		folders++
		report(folders, files, relative)
		entries, err := source.Children(ctx, folder.ID, folder.ResourceKey)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var driveErr *Error
			if errors.As(err, &driveErr) && driveErr.Code == "needs_login" {
				return err
			}
			p.Errors = append(p.Errors, Note{Path: relative, Code: "list-failed", Message: err.Error()})
			return nil
		}
		unique := map[string]bool{}
		groups := map[string][]File{}
		names := map[string]string{}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if unique[entry.ID] {
				continue
			}
			unique[entry.ID] = true
			total++
			if total > 100000 {
				return errors.New("Drive tree exceeds the 100,000-item planning limit")
			}
			name := pathguard.DriveName(entry.Name)
			rel := path.Join(relative, name)
			if entry.MIME == ShortcutMIME {
				if matches(exclude, name, rel) {
					p.Filtered++
					continue
				}
				report(folders, files, rel)
				target, err := followShortcut(ctx, source, entry)
				if err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					var driveErr *Error
					if errors.As(err, &driveErr) && driveErr.Code == "needs_login" {
						return err
					}
					note := Note{Path: rel, Code: "shortcut", Message: "The shortcut could not be followed: " + err.Error()}
					if driveErr != nil && driveErr.Code == "unavailable" {
						p.Errors = append(p.Errors, note) // may well work next time
					} else {
						p.Skips = append(p.Skips, note)
					}
					continue
				}
				entry = target
			}
			if exportable(entry) && job.ExportGoogle {
				// An exclude pattern may be written for the document's name or the file's.
				if matches(exclude, name, rel) {
					p.Filtered++
					continue
				}
				entry = exported(entry)
				name = pathguard.DriveName(entry.Name)
				rel = path.Join(relative, name)
			}
			if strings.HasPrefix(entry.MIME, "application/vnd.google-apps.") && entry.MIME != FolderMIME {
				message := "This exists online only, so there is no file to download."
				if exportable(entry) {
					message = "This is a Google document. To get it as a PDF or Excel file, change \"Google documents\" in the job."
				}
				p.Skips = append(p.Skips, Note{Path: rel, Code: "native", Message: message})
				continue
			}
			if matches(exclude, name, rel) || (entry.MIME != FolderMIME && len(include) > 0 && !matches(include, name, rel)) {
				p.Filtered++
				continue
			}
			if err = pathguard.Relative(rel); err != nil {
				p.Errors = append(p.Errors, Note{Path: rel, Code: "unsafe-name", Message: err.Error()})
				continue
			}
			key := Fold(name)
			groups[key] = append(groups[key], entry)
			if names[key] == "" || name < names[key] {
				names[key] = name
			}
		}
		separate(groups, names)
		keys := make([]string, 0, len(groups))
		for key := range groups {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if err := ctx.Err(); err != nil {
				return err
			}
			group := groups[key]
			if len(group) > 1 {
				ids := []string{}
				for _, entry := range group {
					ids = append(ids, entry.ID)
				}
				sort.Strings(ids)
				p.Errors = append(p.Errors, Note{Path: path.Join(relative, names[key]), Code: "conflict", Message: "Two folders, or a folder and a file, have this same name at the source, so neither was downloaded. Rename one of them there, or exclude it.", IDs: ids})
				continue
			}
			entry := group[0]
			name := pathguard.DriveName(entry.Name)
			rel := path.Join(relative, name)
			target := path.Join(p.Destination, rel)
			if entry.MIME == FolderMIME {
				if err = walk(entry, rel, branch, depth+1); err != nil {
					return err
				}
				continue
			}
			files++
			report(folders, files, rel)
			if target, err = existingName(target); err != nil {
				p.Errors = append(p.Errors, Note{Path: rel, Code: "conflict", Message: err.Error()})
				continue
			}
			size, sizeErr := entry.ByteSize()
			if sizeErr != nil {
				p.Errors = append(p.Errors, Note{Path: rel, Code: "invalid-metadata", Message: sizeErr.Error()})
				continue
			}
			if entry.Capabilities != nil && !entry.Capabilities.CanDownload {
				p.Errors = append(p.Errors, Note{Path: rel, Code: "cannot-download", Message: "Google Drive does not permit downloading this item."})
				continue
			}
			if entry.Export == "" && size == nil && entry.MD5 == "" && entry.SHA256 == "" && entry.QuickXor == "" {
				p.Errors = append(p.Errors, Note{Path: rel, Code: "invalid-metadata", Message: "Drive supplied no size or checksum to verify this file."})
				continue
			}
			info, inspectErr := transfer.InspectInfo(root, target)
			if inspectErr != nil {
				p.Errors = append(p.Errors, Note{Path: rel, Code: "destination", Message: "Destination cannot be safely inspected: " + inspectErr.Error()})
				continue
			}
			reason := "new file"
			if info != nil {
				if job.Compare.Mode == "all" {
					reason = "all files"
				} else {
					reason, err = diffReason(ctx, root, target, info, entry, job.Compare)
					if err != nil {
						if ctx.Err() != nil {
							return ctx.Err()
						}
						p.Errors = append(p.Errors, Note{Path: rel, Code: "no-checksum", Message: err.Error()})
						continue
					}
					if reason == "" {
						p.Unchanged++
						p.Actions = append(p.Actions, model.PreviewAction{RelativePath: target, Action: "unchanged", Reason: "Matches the selected comparison", Bytes: size})
						continue
					}
				}
			} else if job.Compare.Mode == "all" {
				reason = "all files"
			}
			before := transfer.Destination{}
			if info != nil {
				before, err = transfer.InspectContext(ctx, root, target)
				if err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					p.Errors = append(p.Errors, Note{Path: rel, Code: "destination", Message: "Destination could not be fingerprinted safely."})
					continue
				}
			}
			p.Copies = append(p.Copies, Copy{RelativePath: target, File: entry, Destination: before, Reason: reason})
			p.Actions = append(p.Actions, model.PreviewAction{RelativePath: target, Action: "download", Reason: reason, Bytes: size, Overwrites: before.Exists})
		}
		return nil
	}
	err = walk(item, "", map[string]bool{}, 0)
	return p, err
}

// followShortcut returns what a shortcut inside the source folder points at, under the
// shortcut's own name. A folder that leads back to itself is caught by the walk.
func followShortcut(ctx context.Context, source Source, shortcut File) (File, error) {
	item := shortcut
	for hop := 0; item.MIME == ShortcutMIME; hop++ {
		if hop >= 3 {
			return File{}, errors.New("it leads through more than three other shortcuts")
		}
		key := item.Shortcut.TargetResourceKey
		target, err := source.Metadata(ctx, item.Shortcut.TargetID, key)
		if err != nil {
			return File{}, err
		}
		if target.ResourceKey == "" {
			target.ResourceKey = key
		}
		item = target
	}
	item.Name = shortcut.Name
	return item, nil
}
func checkExistingName(root *os.Root, target string) error {
	return nameChecker(root)(target)
}

// CheckExistingName refuses portable case/Unicode aliases at any destination component.
func CheckExistingName(root *os.Root, target string) error {
	if err := pathguard.Relative(target); err != nil {
		return err
	}
	return nameChecker(root)(target)
}

// FileSelected uses the same include/exclude rules for both source providers.
func FileSelected(include, exclude []string, name, relative string) bool {
	inc, exc := compileGlobs(include), compileGlobs(exclude)
	return (len(inc) == 0 || matches(inc, name, relative)) && !matches(exc, name, relative)
}

// separate gives every file of a folder a destination name of its own. Drive allows any
// number of files with one name. Exact copies are downloaded once. Files that differ are
// all kept: the first by ID has the plain name, as in FileBridge 2, the others a number.
// Groups with a folder in them stay as they are and are reported.
func separate(groups map[string][]File, names map[string]string) {
	keys := make([]string, 0, len(groups))
	for key, group := range groups {
		if len(group) > 1 && !slices.ContainsFunc(group, func(entry File) bool { return entry.MIME == FolderMIME }) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		group := slices.Clone(groups[key])
		sort.Slice(group, func(i, j int) bool { return group[i].ID < group[j].ID })
		different := []File{}
		for _, entry := range group {
			if !slices.ContainsFunc(different, func(kept File) bool { return sameContent(kept, entry) }) {
				different = append(different, entry)
			}
		}
		groups[key] = different[:1]
		number := 2
		for _, entry := range different[1:] {
			plain := pathguard.DriveName(entry.Name)
			extension := path.Ext(plain)
			for ; ; number++ {
				entry.Name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(plain, extension), number, extension)
				if _, taken := groups[Fold(entry.Name)]; !taken {
					break
				}
			}
			groups[Fold(entry.Name)], names[Fold(entry.Name)] = []File{entry}, entry.Name
		}
	}
}

// sameContent is true only when the source's own checksums prove it.
func sameContent(a, b File) bool {
	if a.Size != b.Size {
		return false
	}
	return a.MD5 != "" && strings.EqualFold(a.MD5, b.MD5) || a.SHA256 != "" && strings.EqualFold(a.SHA256, b.SHA256) || a.QuickXor != "" && a.QuickXor == b.QuickXor
}

// nameChecker refuses a name that exists with other capitals.
func nameChecker(root *os.Root) func(string) error {
	resolve := nameResolver(root)
	return func(target string) error {
		existing, err := resolve(target)
		if err == nil && existing != target {
			err = errors.New("An existing destination name differs only by case or Unicode normalization. Resolve it before updating this path.")
		}
		return err
	}
}

// nameResolver returns a path the way it is already spelled at the destination. Windows
// sees "Helmet and Armor" and "helmet and armor" as one folder, so a second one is never
// made beside the first.
func nameResolver(root *os.Root) func(string) (string, error) {
	cache := map[string]map[string][]string{}
	return func(target string) (string, error) {
		parts := strings.Split(target, "/")
		parent := "."
		for i, segment := range parts {
			names, known := cache[parent]
			if !known {
				directory, err := root.Open(parent)
				if errors.Is(err, os.ErrNotExist) {
					cache[parent] = nil
					break
				}
				if err != nil {
					return "", err
				}
				entries, err := directory.ReadDir(-1)
				directory.Close()
				if err != nil {
					return "", err
				}
				names = map[string][]string{}
				for _, entry := range entries {
					key := Fold(entry.Name())
					names[key] = append(names[key], entry.Name())
				}
				cache[parent] = names
			}
			if names == nil {
				break
			}
			if existing := names[Fold(segment)]; len(existing) > 0 && !slices.Contains(existing, segment) {
				if len(existing) > 1 {
					return "", errors.New("The destination has this name more than once, differing only in capitals. Keep one of them and run the job again.")
				}
				parts[i] = existing[0]
			}
			parent = path.Join(parent, parts[i])
		}
		return strings.Join(parts, "/"), nil
	}
}
func diffReason(ctx context.Context, root *os.Root, target string, info os.FileInfo, remote File, compare model.Compare) (string, error) {
	modified := remote.ModifiedAt()
	if remote.Export != "" {
		// The date is all there is to compare, whatever the job compares its files by.
		compare = model.Compare{Time: true, NewerOnly: compare.NewerOnly}
	}
	if compare.Time && !modified.IsZero() {
		delta := modified.Sub(info.ModTime())
		if compare.NewerOnly {
			if delta > 2*time.Second {
				return "source newer", nil
			}
		} else if delta > 2*time.Second || delta < -2*time.Second {
			return "time differs", nil
		}
	}
	size, err := remote.ByteSize()
	if err != nil {
		return "", err
	}
	if compare.Size && size != nil && *size != info.Size() {
		return "size differs", nil
	}
	if compare.Content {
		hash, want, text := md5.New(), strings.ToLower(remote.MD5), func(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }
		if want == "" && remote.QuickXor != "" {
			hash, want, text = quickxor.New(), remote.QuickXor, quickxor.Text
		}
		if want == "" {
			return "", errors.New("The source provides no checksum for content comparison")
		}
		file, err := root.Open(target)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(hash, &contextReader{ctx: ctx, source: file})
		file.Close()
		if err != nil {
			return "", err
		}
		if text(hash) != want {
			return "content differs", nil
		}
	}
	return "", nil
}

type contextReader struct {
	ctx    context.Context
	source io.Reader
}

func (r *contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(buffer)
}

func compileGlobs(patterns []string) []*regexp.Regexp {
	out := []*regexp.Regexp{}
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(strings.ReplaceAll(pattern, "\\", "/"))
		if pattern == "" {
			continue
		}
		if pattern == "*.*" {
			pattern = "*"
		}
		var b strings.Builder
		b.WriteString("(?i)^")
		runes := []rune(pattern)
		for i := 0; i < len(runes); i++ {
			switch runes[i] {
			case '*':
				b.WriteString("[^/]*")
			case '?':
				b.WriteString("[^/]")
			case '#':
				b.WriteString("[0-9]")
			case '[':
				end := i + 1
				neg := end < len(runes) && runes[end] == '!'
				if neg {
					end++
				}
				start := end
				for end < len(runes) && runes[end] != ']' {
					end++
				}
				if end == len(runes) || end == start {
					b.WriteString(`\[`)
					continue
				}
				b.WriteByte('[')
				if neg {
					b.WriteString("^/")
				}
				for _, r := range runes[start:end] {
					if strings.ContainsRune(`\]^`, r) {
						b.WriteByte('\\')
					}
					b.WriteRune(r)
				}
				b.WriteByte(']')
				i = end
			default:
				b.WriteString(regexp.QuoteMeta(string(runes[i])))
			}
		}
		b.WriteByte('$')
		rx, err := regexp.Compile(b.String())
		if err != nil {
			rx = regexp.MustCompile("(?i)^" + regexp.QuoteMeta(pattern) + "$")
		}
		out = append(out, rx)
	}
	return out
}
func matches(patterns []*regexp.Regexp, name, relative string) bool {
	for _, rx := range patterns {
		if rx.MatchString(name) || rx.MatchString(relative) {
			return true
		}
	}
	return false
}
func (p Plan) Issues() []model.Issue {
	out := []model.Issue{}
	for _, note := range p.Errors {
		out = append(out, model.Issue{Path: note.Path, Code: note.Code, Message: note.Message, Blocking: false})
	}
	for _, note := range p.Skips {
		out = append(out, model.Issue{Path: note.Path, Code: note.Code, Message: note.Message, Blocking: false})
	}
	return out
}
func (p Plan) Counts() model.Counts {
	files, overwrites := len(p.Copies), 0
	var bytes int64
	known := true
	for _, copy := range p.Copies {
		size, err := copy.File.ByteSize()
		if err != nil || size == nil {
			known = false
		} else {
			bytes += *size
		}
		if copy.Destination.Exists {
			overwrites++
		}
	}
	var byteCount *int64
	if known {
		byteCount = &bytes
	}
	return model.Counts{Files: &files, Bytes: byteCount, Overwrites: &overwrites, Unchanged: p.Unchanged}
}
func (p Plan) Summary() string {
	return fmt.Sprintf("%d files to download, %d unchanged, %d conflicts/errors", len(p.Copies), p.Unchanged, len(p.Errors))
}
