// Package transfer owns the boundary between provider bytes and destination files.
// A journal must durably save each transition before Put returns. The executor
// never writes through an unrooted path and never copies over an existing file.
package transfer

import (
	"context"
	"crypto/md5" // Provider checksums are an integrity signal, not authentication.
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/pathguard"
	"github.com/TeeJS/filebridge/v3/internal/quickxor"
)

// RootBinding names one enrollment of a destination root: its generation and the
// hash of its marker. The zero value means "no binding" and is only for low-level
// fixtures; the engine always supplies a real one.
type RootBinding struct {
	Generation int64  `json:"generation"`
	Hash       string `json:"hash"`
}

// BindingChangedFault is the fixed fault text of an intent that was written under a
// different enrollment of its root than the one now active.
const BindingChangedFault = "destination binding changed; recovery files were left untouched for review"

// ErrPublishRefused reports that Spec.BeforePublish refused the publication. The
// staged file, and the preserved prior file if there is one, are left for recovery.
var ErrPublishRefused = errors.New("publication refused before the destination was changed")

type Intent struct {
	ID           string    `json:"id"`
	RunID        string    `json:"runId"`
	RootID       string    `json:"rootId"`
	RelativePath string    `json:"relativePath"`
	State        string    `json:"state"`
	Outcome      string    `json:"outcome,omitempty"`
	SHA256       string    `json:"sha256,omitempty"`
	Bytes        int64     `json:"bytes"`
	Fault        string    `json:"fault,omitempty"`
	UpdatedAt    time.Time `json:"updatedAt"`

	// RootBinding is the enrollment the write was made under. Recovery acts only
	// while it is still the root's active one. Records from before bindings have none.
	RootBinding RootBinding `json:"rootBinding"`
}

func (i Intent) stage() string {
	return path.Join(path.Dir(i.RelativePath), ".filebridge3-"+i.ID+".part")
}
func (i Intent) backup() string {
	return path.Join(path.Dir(i.RelativePath), ".filebridge3-"+i.ID+".backup")
}
func (i Intent) probe() string {
	return path.Join(path.Dir(i.RelativePath), ".filebridge3-"+i.ID+".probe")
}
func (i Intent) probeNext() string { return i.probe() + "-next" }

// RecoveryArtifactPaths names only the journal-derived candidates. It never
// opens the destination or claims that any candidate currently exists.
func (i Intent) RecoveryArtifactPaths() ([]string, error) {
	if !validDigest(i.ID, 16) || i.ID != strings.ToLower(i.ID) || pathguard.Relative(i.RelativePath) != nil {
		return nil, errors.New("invalid recovery record")
	}
	return []string{i.stage(), i.backup(), i.probe(), i.probeNext()}, nil
}

type Journal interface {
	Put(context.Context, Intent) error
	Pending(context.Context) ([]Intent, error)
}

// Destination is captured when the run is planned. SHA256 is required for an
// existing destination; a metadata-only check cannot detect same-size edits.
type Destination struct {
	Exists bool   `json:"exists"`
	SHA256 string `json:"sha256,omitempty"`
}

type Spec struct {
	RunID, RootID, RelativePath string
	ExpectedBytes               *int64
	ExpectedMD5                 string
	ExpectedSHA256              string
	ExpectedQuickXor            string // base64, as OneDrive reports it
	Destination                 Destination
	ModifiedAt                  time.Time

	// RootBinding must equal the Writer's. It is copied into the intent.
	RootBinding RootBinding

	// BeforePublish, when set, is asked twice: once after the download is verified and
	// before anything is created beside or moved from an existing name, and once
	// immediately before the final publication. An error stops the write there.
	BeforePublish func(context.Context) error `json:"-"`
}

type Result struct {
	IntentID string   `json:"intentId"`
	Bytes    int64    `json:"bytes"`
	SHA256   string   `json:"sha256"`
	Warnings []string `json:"warnings,omitempty"`
}

type Writer struct {
	Root     *os.Root
	Journal  Journal
	FileMode os.FileMode
	DirMode  os.FileMode

	// RootBinding is the active enrollment of Root. Writes made under another one
	// are refused, and recovery leaves their files alone.
	RootBinding RootBinding

	// Exactly one Writer is held by the engine for each configured root.
	// A Writer must not be copied. Several writes hold this gate together, each with a
	// path of its own; recovery holds it alone, because it collects the files of any
	// write that is not finished.
	mu                  sync.RWMutex
	paths               pathLocks
	warnedDirectorySync atomic.Bool
	// Fault-injection seam for filesystem capability and publication tests.
	rename func(*os.Root, string, string) error
}

// pathLocks lets one write at a time have a destination path.
type pathLocks struct {
	mu   sync.Mutex
	held map[string]chan struct{}
}

func (p *pathLocks) take(ctx context.Context, name string) (func(), error) {
	key := strings.ToLower(name) // the share may not tell capitals apart
	for {
		p.mu.Lock()
		busy, taken := p.held[key]
		if !taken {
			if p.held == nil {
				p.held = map[string]chan struct{}{}
			}
			done := make(chan struct{})
			p.held[key] = done
			p.mu.Unlock()
			return func() {
				p.mu.Lock()
				delete(p.held, key)
				p.mu.Unlock()
				close(done)
			}, nil
		}
		p.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (w *Writer) move(old, next string) error {
	if w.rename != nil {
		return w.rename(w.Root, old, next)
	}
	return renameNoReplace(w.Root, old, next)
}

// Inspect fails on unreadable paths, symlinks or nonregular files. It never
// interprets an access error as a missing destination.
func Inspect(root *os.Root, name string) (Destination, error) {
	return InspectContext(context.Background(), root, name)
}

func InspectContext(ctx context.Context, root *os.Root, name string) (Destination, error) {
	if err := pathguard.Relative(name); err != nil {
		return Destination{}, err
	}
	if err := noLinks(root, name); err != nil {
		return Destination{}, err
	}
	return inspectFileContext(ctx, root, name)
}

// InspectInfo performs the same safety checks without hashing unchanged files.
// A missing file returns nil; access failures and legacy recovery artifacts fail.
func InspectInfo(root *os.Root, name string) (os.FileInfo, error) {
	if err := pathguard.Relative(name); err != nil {
		return nil, err
	}
	if err := noLinks(root, name); err != nil {
		return nil, err
	}
	for _, suffix := range []string{".~fsync-old", ".~fsync-dl"} {
		if _, err := root.Lstat(name + suffix); err == nil {
			return nil, errors.New("legacy recovery file exists; reconcile it before this run")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	file, err := root.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("destination is not a readable regular file")
	}
	return info, nil
}

// inspectFile also serves derived private staging/backup names, which are not
// accepted from jobs. Its callers must validate or derive the relative name.
func inspectFile(root *os.Root, name string) (Destination, error) {
	return inspectFileContext(context.Background(), root, name)
}
func inspectFileContext(ctx context.Context, root *os.Root, name string) (Destination, error) {
	f, err := root.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return Destination{}, nil
	}
	if err != nil {
		return Destination{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return Destination{}, fmt.Errorf("destination is not a readable regular file")
	}
	h := sha256.New()
	if _, err := io.Copy(h, &contextReader{ctx: ctx, source: f}); err != nil {
		return Destination{}, err
	}
	return Destination{Exists: true, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

func noLinks(root *os.Root, name string) error {
	parts := strings.Split(name, "/")
	for n := range parts {
		info, err := root.Lstat(strings.Join(parts[:n+1], "/"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || (n < len(parts)-1 && !info.IsDir()) {
			return fmt.Errorf("destination path contains a link or non-directory component")
		}
	}
	return nil
}

func (w *Writer) Write(ctx context.Context, spec Spec, source io.Reader) (out Result, err error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	defer func() {
		if err != nil {
			err = safeFailure(err)
		}
	}()
	if w.Root == nil || w.Journal == nil || source == nil || spec.RunID == "" || spec.RootID == "" {
		return out, errors.New("writer requires a root, durable journal, source and run identity")
	}
	// Checked before the journal, the source or the destination is touched.
	if spec.RootBinding != w.RootBinding {
		return out, errors.New("destination binding does not match this root; preview again")
	}
	if err := pathguard.Relative(spec.RelativePath); err != nil {
		return out, err
	}
	if spec.ExpectedBytes != nil && (*spec.ExpectedBytes < 0 || *spec.ExpectedBytes == math.MaxInt64) {
		return out, errors.New("expected size is outside the supported range")
	}
	if spec.Destination.Exists && !validDigest(spec.Destination.SHA256, 32) {
		return out, errors.New("existing destination needs a SHA-256 fingerprint")
	}
	if (spec.ExpectedMD5 != "" && !validDigest(spec.ExpectedMD5, 16)) || (spec.ExpectedSHA256 != "" && !validDigest(spec.ExpectedSHA256, 32)) {
		return out, errors.New("invalid expected checksum")
	}
	release, err := w.paths.take(ctx, spec.RelativePath)
	if err != nil {
		return out, err
	}
	defer release()
	if err := noLinks(w.Root, spec.RelativePath); err != nil {
		return out, err
	}
	for _, suffix := range []string{".~fsync-old", ".~fsync-dl"} {
		if _, err := w.Root.Lstat(spec.RelativePath + suffix); err == nil {
			return out, errors.New("legacy recovery file exists; reconcile it before this run")
		} else if !errors.Is(err, os.ErrNotExist) {
			return out, err
		}
	}
	dirMode := w.DirMode
	if dirMode == 0 {
		dirMode = FolderMode
	}
	if err := MakeFolders(w.Root, path.Dir(spec.RelativePath), dirMode.Perm()); err != nil {
		return out, err
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return out, err
	}
	i := Intent{ID: hex.EncodeToString(token[:]), RunID: spec.RunID, RootID: spec.RootID, RootBinding: spec.RootBinding, RelativePath: spec.RelativePath, State: "writing"}
	out.IntentID = i.ID
	if err := w.save(ctx, &i); err != nil {
		return out, fmt.Errorf("record write intent: %w", err)
	}
	// Set when BeforePublish refused. The root may no longer be the one this write
	// was approved for, so nothing more is moved or removed in it now; the journal
	// keeps the intent for a later recovery under a matching binding.
	refused := false
	beforePublish := func() error {
		if spec.BeforePublish == nil {
			return nil
		}
		if err := spec.BeforePublish(ctx); err != nil {
			refused = true
			return fmt.Errorf("%w: %v", ErrPublishRefused, err)
		}
		return nil
	}
	// Reconcile only this finished write while it still has its path. Stage and backup
	// names carry the intent's ID, so this never collects those of another write.
	defer func() {
		if err != nil {
			i.Fault = scrub(err.Error())
			_ = w.save(context.WithoutCancel(ctx), &i)
			if i.State != "committed" && !refused {
				_ = w.recoverOne(context.WithoutCancel(ctx), &i)
			}
		}
	}()
	f, err := w.Root.OpenFile(i.stage(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return out, err
	}
	h, m, q := sha256.New(), md5.New(), quickxor.New()
	reader := io.Reader(&contextReader{ctx: ctx, source: source})
	if spec.ExpectedBytes != nil {
		reader = io.LimitReader(reader, *spec.ExpectedBytes+1)
	}
	sinks := []io.Writer{f, h, m}
	if spec.ExpectedQuickXor != "" {
		sinks = append(sinks, q)
	}
	i.Bytes, err = io.Copy(io.MultiWriter(sinks...), reader)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return out, fmt.Errorf("stage download: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	stagedDigest := hex.EncodeToString(h.Sum(nil))
	if (spec.ExpectedBytes != nil && i.Bytes != *spec.ExpectedBytes) || (spec.ExpectedMD5 != "" && !strings.EqualFold(spec.ExpectedMD5, hex.EncodeToString(m.Sum(nil)))) || (spec.ExpectedSHA256 != "" && !strings.EqualFold(spec.ExpectedSHA256, stagedDigest)) || (spec.ExpectedQuickXor != "" && spec.ExpectedQuickXor != quickxor.Text(q)) {
		return out, errors.New("download size or checksum did not match the source")
	}
	i.SHA256 = stagedDigest
	// Stamp and make the verified stage readable before publication. A crash
	// after publication preserves this metadata along with the verified bytes.
	fileMode := w.FileMode
	if fileMode == 0 {
		fileMode = FileMode
	}
	stage, err := w.Root.OpenFile(i.stage(), os.O_RDWR, 0)
	if err != nil {
		return out, err
	}
	modeErr := stage.Chmod(fileMode.Perm())
	if !spec.ModifiedAt.IsZero() {
		if timeErr := setTimes(w.Root, i.stage(), time.Now(), spec.ModifiedAt); timeErr != nil {
			out.Warnings = append(out.Warnings, "download verified, but source timestamp could not be set")
		}
	}
	syncErr := stage.Sync()
	stage.Close()
	if modeErr != nil {
		return out, modeErr
	}
	if syncErr != nil {
		return out, syncErr
	}
	i.State = "verified"
	if err := w.save(ctx, &i); err != nil {
		return out, err
	}
	// First question: the download is verified and nothing but the stage exists yet.
	if err := beforePublish(); err != nil {
		return out, err
	}
	// Prove the same-directory, no-replace primitive before moving an old
	// destination. No hard-link support is required or assumed.
	probe, err := w.Root.OpenFile(i.probe(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return out, err
	}
	if err := probe.Close(); err != nil {
		return out, err
	}
	if err := w.move(i.probe(), i.probeNext()); err != nil {
		return out, fmt.Errorf("destination does not support safe no-replace publication: %w", err)
	}
	if err := w.Root.Remove(i.probeNext()); err != nil {
		return out, err
	}
	dest, err := Inspect(w.Root, i.RelativePath)
	if err != nil {
		return out, err
	}
	if dest.Exists != spec.Destination.Exists || (dest.Exists && !strings.EqualFold(dest.SHA256, spec.Destination.SHA256)) {
		return out, errors.New("destination changed since preview; preview again")
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	i.State = "replacing"
	if err := w.save(ctx, &i); err != nil {
		return out, err
	}
	if dest.Exists {
		if _, err := w.Root.Lstat(i.backup()); err == nil {
			return out, errors.New("recovery backup name already exists")
		} else if !errors.Is(err, os.ErrNotExist) {
			return out, err
		}
		if err := w.move(i.RelativePath, i.backup()); err != nil {
			return out, fmt.Errorf("preserve prior destination: %w", err)
		}
		backup, err := inspectFile(w.Root, i.backup())
		if err != nil || !backup.Exists || !strings.EqualFold(backup.SHA256, spec.Destination.SHA256) {
			return out, errors.New("destination changed while replacement began; previous content preserved for recovery")
		}
		i.State = "preserved"
		if err := w.save(ctx, &i); err != nil {
			return out, err
		}
	}
	// Second question, immediately before the name is given to the new file. A
	// refusal here leaves the stage and, for a replacement, the preserved prior file.
	if err := beforePublish(); err != nil {
		return out, err
	}
	// Native no-replace rename publishes without clobbering a new file that
	// appeared after the fingerprint check or the prior-file preservation.
	if err := w.move(i.stage(), i.RelativePath); err != nil {
		return out, fmt.Errorf("publish without overwrite; recovery may be required: %w", err)
	}
	if err := syncParent(w.Root, i.RelativePath); err != nil {
		if !w.warnedDirectorySync.Swap(true) {
			out.Warnings = append(out.Warnings, "filesystem does not support directory flush; power-loss durability is limited")
		}
	}
	i.State = "committed"
	i.Outcome = "committed"
	if err := w.save(context.WithoutCancel(ctx), &i); err != nil {
		return out, fmt.Errorf("file committed; journal recovery required: %w", err)
	}
	if err := w.cleanup(context.WithoutCancel(ctx), &i); err != nil {
		out.Warnings = append(out.Warnings, "download committed; recovery-file cleanup is pending")
	}
	out.Bytes, out.SHA256 = i.Bytes, i.SHA256
	return out, nil
}

func (w *Writer) save(ctx context.Context, i *Intent) error {
	i.UpdatedAt = time.Now().UTC()
	return w.Journal.Put(ctx, *i)
}

func (w *Writer) cleanup(ctx context.Context, i *Intent) error {
	for _, name := range []string{i.stage(), i.backup(), i.probe(), i.probeNext()} {
		if err := w.Root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	i.State = "cleaned"
	return w.save(ctx, i)
}

// Recover reconciles only journal-owned files under this configured root.
// Conflicting final files are preserved along with their backups for human review.
func (w *Writer) Recover(ctx context.Context, rootID string) []error {
	w.mu.Lock()
	defer w.mu.Unlock()
	intents, err := w.Journal.Pending(ctx)
	if err != nil {
		return []error{err}
	}
	var failures []error
	for _, i := range intents {
		if i.RootID != rootID {
			continue
		}
		// An intent from another enrollment of this root, or from before bindings
		// existed, describes files in a tree this Writer may not be looking at.
		// Decided before anything on disk is inspected, moved or removed. It is
		// not a failure of the root: new work under the active binding may go on.
		if i.RootBinding != w.RootBinding {
			i.State = "needs_review"
			i.Fault = BindingChangedFault
			if err := w.save(ctx, &i); err != nil {
				failures = append(failures, fmt.Errorf("intent %s: %w", i.ID, err))
			}
			continue
		}
		if err := w.recoverOne(ctx, &i); err != nil {
			failures = append(failures, fmt.Errorf("intent %s: %w", i.ID, err))
		}
	}
	return failures
}

func (w *Writer) recoverOne(ctx context.Context, i *Intent) error {
	if !validDigest(i.ID, 16) || i.ID != strings.ToLower(i.ID) || pathguard.Relative(i.RelativePath) != nil {
		return errors.New("invalid recovery record")
	}
	publicationPossible := i.State == "replacing" || i.State == "preserved" || i.State == "committed" || i.Outcome == "committed"
	var current Destination
	var err error
	if publicationPossible && validDigest(i.SHA256, 32) {
		current, err = Inspect(w.Root, i.RelativePath)
	} else {
		var info os.FileInfo
		info, err = w.Root.Lstat(i.RelativePath)
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		} else if err == nil {
			current.Exists = true
			if !info.Mode().IsRegular() {
				err = errors.New("destination is no longer a regular file")
			}
		}
	}
	if err != nil {
		return err
	}
	if publicationPossible && validDigest(i.SHA256, 32) && current.Exists && strings.EqualFold(i.SHA256, current.SHA256) {
		i.State = "committed"
		i.Outcome = "committed"
		if err := w.save(ctx, i); err != nil {
			return err
		}
		return w.cleanup(ctx, i)
	}
	if i.State == "committed" || i.Outcome == "committed" {
		i.State = "needs_review"
		i.Fault = "committed destination is missing or changed; recovery requires review"
		if err := w.save(ctx, i); err != nil {
			return err
		}
		return errors.New("committed destination is missing or changed; recovery requires review")
	}
	backup, err := w.Root.Lstat(i.backup())
	if err == nil {
		if !backup.Mode().IsRegular() || current.Exists {
			i.State = "needs_review"
			i.Fault = "recovery conflicts with current destination; both files preserved"
			if err := w.save(ctx, i); err != nil {
				return err
			}
			return errors.New("recovery conflicts with current destination; both files preserved")
		}
		if err := w.move(i.backup(), i.RelativePath); err != nil {
			return fmt.Errorf("restore previous file: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	i.State = "interrupted"
	i.Outcome = "interrupted"
	if err := w.save(ctx, i); err != nil {
		return err
	}
	return w.cleanup(ctx, i)
}

func validDigest(value string, bytes int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == bytes
}

var urlText = regexp.MustCompile(`(?i)https?://[^\s<>]+`)

func scrub(message string) string { return urlText.ReplaceAllString(message, "<redacted URL>") }

type scrubbedError struct {
	message  string
	sentinel error
}

func (e scrubbedError) Error() string        { return e.message }
func (e scrubbedError) Is(target error) bool { return e.sentinel != nil && target == e.sentinel }
func safeFailure(err error) error {
	e := scrubbedError{message: scrub(err.Error())}
	for _, sentinel := range []error{ErrPublishRefused, context.Canceled, context.DeadlineExceeded, os.ErrNotExist, os.ErrExist, os.ErrPermission} {
		if errors.Is(err, sentinel) {
			e.sentinel = sentinel
			break
		}
	}
	return e
}

func syncParent(root *os.Root, relative string) error {
	f, err := root.Open(path.Dir(relative))
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

type contextReader struct {
	ctx    context.Context
	source io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(p)
}
