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
	checkName := nameChecker(root)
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
			if entry.MIME == LinkMIME {
				p.Skips = append(p.Skips, Note{Path: rel, Code: "link", Message: "This is a link or junction on the server. FileBridge does not follow it; use a job for the folder it leads to."})
				continue
			}
			if strings.HasPrefix(entry.MIME, "application/vnd.google-apps.") && entry.MIME != FolderMIME {
				p.Skips = append(p.Skips, Note{Path: rel, Code: "native", Message: "This exists online only, like a Google document or a OneNote notebook; there is no file to download."})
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
				p.Errors = append(p.Errors, Note{Path: path.Join(relative, names[key]), Code: "conflict", Message: "Different Drive items map to the same destination name. Rename or exclude the conflicting item in Drive.", IDs: ids})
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
			if err = checkName(target); err != nil {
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
			if size == nil && entry.MD5 == "" && entry.SHA256 == "" && entry.QuickXor == "" {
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
func nameChecker(root *os.Root) func(string) error {
	cache := map[string]map[string]string{}
	return func(target string) error {
		parts := strings.Split(target, "/")
		parent := "."
		for _, segment := range parts {
			names, known := cache[parent]
			if !known {
				directory, err := root.Open(parent)
				if errors.Is(err, os.ErrNotExist) {
					cache[parent] = nil
					return nil
				}
				if err != nil {
					return err
				}
				entries, err := directory.ReadDir(-1)
				directory.Close()
				if err != nil {
					return err
				}
				names = map[string]string{}
				for _, entry := range entries {
					key := Fold(entry.Name())
					if previous, exists := names[key]; exists && previous != entry.Name() {
						names[key] = "\x00"
					} else {
						names[key] = entry.Name()
					}
				}
				cache[parent] = names
			}
			if names == nil {
				return nil
			}
			if existing, ok := names[Fold(segment)]; ok && existing != segment {
				return errors.New("An existing destination name differs only by case or Unicode normalization. Resolve it before updating this path.")
			}
			parent = path.Join(parent, segment)
		}
		return nil
	}
}
func diffReason(ctx context.Context, root *os.Root, target string, info os.FileInfo, remote File, compare model.Compare) (string, error) {
	modified := remote.ModifiedAt()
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
