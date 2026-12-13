package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

const rootMarkerName = ".filebridge3-root"
const rootBindingKind = "root_binding"
const changedRootBinding = "The destination enrollment changed; create a new preview after checking the mount."

// BackupDestinationPaths keeps decoding of the encrypted binding private to its
// owning package. The offline CLI uses paths only to refuse unsafe output, never
// as a DTO or as authority to access a destination.
func BackupDestinationPaths(ctx context.Context, state *store.Store) ([]string, error) {
	rows, err := state.Scan(ctx, store.Query{Kind: rootBindingKind, Limit: 100000})
	if err != nil {
		return nil, err
	}
	if rows.Total > len(rows.Items) {
		return nil, errors.New("destination index exceeds the supported backup limit")
	}
	paths := make([]string, 0, len(rows.Items))
	for _, row := range rows.Items {
		path, err := BackupDestinationPath(row)
		if err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func BackupDestinationPath(row store.Record) (string, error) {
	value, err := store.Decode[rootBindingRecord](row)
	if row.Kind != rootBindingKind || err != nil || value.Path == "" || !filepath.IsAbs(value.Path) {
		return "", errors.New("saved destination path needs review before backup or restore")
	}
	return value.Path, nil
}

type rootMarker struct {
	Format     int       `json:"format"`
	Kind       string    `json:"kind"`
	InstanceID string    `json:"instanceId"`
	RootID     string    `json:"rootId"`
	MarkerID   string    `json:"markerId"`
	EnrolledAt time.Time `json:"enrolledAt"`
}
type rootBindingRecord struct {
	Generation int64
	Marker     []byte
	Path       string // Advisory, encrypted and never returned through the API.
}
type RootEnrollment struct {
	ID, Path                       string
	Generation                     int64
	Resumed, DirectoryFlushLimited bool
}

func markerBinding(value rootBindingRecord, instanceID, rootID string) (transfer.RootBinding, error) {
	if value.Generation < 1 || len(value.Marker) == 0 || len(value.Marker) > 512 {
		return transfer.RootBinding{}, errors.New("invalid destination enrollment")
	}
	var marker rootMarker
	decoder := json.NewDecoder(bytes.NewReader(value.Marker))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&marker) != nil || decoder.Decode(new(any)) != io.EOF || marker.Format != 1 || marker.Kind != "filebridge-destination-root" || marker.InstanceID != instanceID || marker.RootID != rootID || marker.EnrolledAt.IsZero() {
		return transfer.RootBinding{}, errors.New("invalid destination enrollment")
	}
	nonce, err := hex.DecodeString(marker.MarkerID)
	if err != nil || len(nonce) != 32 {
		return transfer.RootBinding{}, errors.New("invalid destination enrollment")
	}
	sum := sha256.Sum256(value.Marker)
	return transfer.RootBinding{Generation: value.Generation, Hash: hex.EncodeToString(sum[:])}, nil
}

func readRootMarker(root *os.Root) ([]byte, error) {
	before, err := root.Lstat(rootMarkerName)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > 512 {
		return nil, errors.New("destination marker is not a small regular file")
	}
	file, err := root.Open(rootMarkerName)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil, errors.New("destination marker changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 513))
	if err != nil {
		return nil, err
	}
	after, err := root.Lstat(rootMarkerName)
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(opened, after) || len(data) > 512 {
		return nil, errors.New("destination marker changed while reading")
	}
	return data, nil
}

func (e *Engine) loadRootBinding(ctx context.Context, id string) (store.Record, rootBindingRecord, transfer.RootBinding, error) {
	row, err := e.State.Get(ctx, rootBindingKind, id)
	if err != nil {
		return row, rootBindingRecord{}, transfer.RootBinding{}, err
	}
	value, err := store.Decode[rootBindingRecord](row)
	if err != nil {
		return row, value, transfer.RootBinding{}, err
	}
	ref, err := markerBinding(value, e.InstanceID, id)
	return row, value, ref, err
}

func (e *Engine) initializeRootBinding(ctx context.Context, id string, root *rootHandle) {
	row, value, ref, err := e.loadRootBinding(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		root.view.Reason = "Destination is not enrolled. Stop the engine and run root-enroll for this root."
		return
	}
	if err != nil {
		root.view.Reason = "Destination enrollment could not be read; inspect local state before enrolling."
		return
	}
	root.binding, root.marker = ref, append([]byte(nil), value.Marker...)
	if row.State != "active" {
		root.view.Reason = "Destination enrollment is unfinished. Stop the engine and finish root-enroll."
		return
	}
	data, err := readRootMarker(root.root)
	if err != nil || !bytes.Equal(data, root.marker) {
		root.view.Reason = "Destination marker is missing or changed. Check the mount before restarting."
		return
	}
	root.view.Available = true
	root.writer = &transfer.Writer{Root: root.root, Journal: e.State, RootBinding: ref}
}

func rootCurrent(ctx context.Context, tx *store.Tx, instanceID, id string, expected transfer.RootBinding) error {
	if expected.Generation < 1 || len(expected.Hash) != 64 {
		return fail("stale_proposal", "This authorization predates destination verification; create a new preview.")
	}
	row, err := tx.Get(ctx, rootBindingKind, id)
	if errors.Is(err, store.ErrNotFound) {
		return fail("stale_proposal", changedRootBinding)
	}
	if err != nil {
		return err
	}
	value, err := store.Decode[rootBindingRecord](row)
	if err != nil {
		return err
	}
	actual, err := markerBinding(value, instanceID, id)
	if err != nil {
		return err
	}
	if row.State != "active" || actual != expected {
		return fail("stale_proposal", changedRootBinding)
	}
	return nil
}

func (e *Engine) latchRoot(id, reason string) error {
	e.mu.Lock()
	if root := e.roots[id]; root != nil {
		root.view.Available = false
		root.view.Reason = reason
	}
	e.mu.Unlock()
	return fail("unavailable", reason)
}

// The binding returned here is the one whose marker was actually checked, so a
// preview cannot snapshot a newer or different enrollment than it verified.
func (e *Engine) rootWithBinding(id string, expected *transfer.RootBinding) (*os.Root, *transfer.Writer, transfer.RootBinding, error) {
	e.mu.Lock()
	root := e.roots[id]
	if e.closed || e.enrolling || root == nil || root.root == nil || !root.view.Available {
		reason := "Destination is not mounted, enrolled or cleared for recovery."
		if root != nil && root.view.Reason != "" {
			reason = root.view.Reason
		}
		e.mu.Unlock()
		return nil, nil, transfer.RootBinding{}, fail("unavailable", reason)
	}
	handle, writer, ref, marker, path := root.root, root.writer, root.binding, root.marker, root.view.Path
	e.mu.Unlock()
	if expected != nil && (*expected != ref || expected.Generation < 1 || len(expected.Hash) != 64) {
		return nil, nil, transfer.RootBinding{}, fail("stale_proposal", changedRootBinding)
	}
	held, err := handle.Stat(".")
	if err != nil {
		return nil, nil, transfer.RootBinding{}, e.latchRoot(id, "Destination could not be checked; restart after checking its mount.")
	}
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(held, current) {
		return nil, nil, transfer.RootBinding{}, e.latchRoot(id, "Destination changed or was unmounted; restart after checking its mount.")
	}
	actual, err := readRootMarker(handle)
	if err != nil || !bytes.Equal(actual, marker) {
		return nil, nil, transfer.RootBinding{}, e.latchRoot(id, "Destination marker is missing or changed; restart after checking its mount.")
	}
	return handle, writer, ref, nil
}

// EnrollRoot is an offline owner operation. serve exposes no route to it and
// never creates, repairs, removes or rewrites a marker. Torn/foreign bytes stay.
func (e *Engine) EnrollRoot(ctx context.Context, p auth.Principal, id, confirm string, replaceMissing bool) (RootEnrollment, error) {
	if err := e.admin(ctx, p); err != nil {
		return RootEnrollment{}, err
	}
	if id == "" || confirm != id {
		return RootEnrollment{}, errors.New("select a configured root with --confirm-root ID")
	}
	e.rootEnrollmentMu.Lock()
	defer e.rootEnrollmentMu.Unlock()
	e.mu.Lock()
	if e.closed || e.stop != nil {
		e.mu.Unlock()
		return RootEnrollment{}, errors.New("destination enrollment requires a stopped engine and its exclusive state lock")
	}
	e.enrolling = true
	root := e.roots[id]
	e.mu.Unlock()
	defer func() { e.mu.Lock(); e.enrolling = false; e.mu.Unlock() }()
	if root == nil || root.root == nil {
		return RootEnrollment{}, errors.New("the configured destination is missing or inaccessible; it was not created")
	}
	current, err := os.Lstat(root.view.Path)
	if err != nil || !current.IsDir() || current.Mode()&os.ModeSymlink != 0 {
		return RootEnrollment{}, errors.New("the destination must be an existing plain directory")
	}
	held, err := root.root.Stat(".")
	if err != nil || !os.SameFile(held, current) {
		return RootEnrollment{}, errors.New("the destination changed; check its mount and restart the enrollment command")
	}
	row, value, ref, loadErr := e.loadRootBinding(ctx, id)
	if loadErr != nil && !errors.Is(loadErr, store.ErrNotFound) {
		return RootEnrollment{}, loadErr
	}
	marker, readErr := readRootMarker(root.root)
	missing := errors.Is(readErr, os.ErrNotExist)
	if readErr != nil && !missing {
		return RootEnrollment{}, errors.New("the destination marker cannot be verified; it was preserved")
	}
	resumed := false
	if loadErr == nil && !replaceMissing {
		if row.State == "active" {
			if missing || !bytes.Equal(marker, value.Marker) {
				return RootEnrollment{}, errors.New("the enrolled marker is missing or changed; check the mount, do not enroll it implicitly")
			}
			return RootEnrollment{ID: id, Path: root.view.Path, Generation: value.Generation, Resumed: true}, nil
		}
		if row.State != "pending" {
			return RootEnrollment{}, errors.New("the destination binding needs review")
		}
		if !missing && !bytes.Equal(marker, value.Marker) {
			return RootEnrollment{}, errors.New("the unfinished marker differs from enrollment; preserve it and review the mount before recovery")
		}
		resumed = true
	} else {
		if replaceMissing && errors.Is(loadErr, store.ErrNotFound) {
			return RootEnrollment{}, errors.New("this root has no enrollment to replace; use root-enroll")
		}
		if !missing {
			return RootEnrollment{}, errors.New("an existing destination marker was preserved; replacement requires its deliberate absence after mount and backup review")
		}
		generation := int64(1)
		if loadErr == nil {
			generation = value.Generation + 1
			if generation <= value.Generation {
				return RootEnrollment{}, errors.New("destination generation exhausted")
			}
		}
		nonce := make([]byte, 32)
		if _, err = rand.Read(nonce); err != nil {
			return RootEnrollment{}, err
		}
		marker, err = json.Marshal(rootMarker{Format: 1, Kind: "filebridge-destination-root", InstanceID: e.InstanceID, RootID: id, MarkerID: hex.EncodeToString(nonce), EnrolledAt: time.Now().UTC()})
		if err != nil {
			return RootEnrollment{}, err
		}
		value = rootBindingRecord{Generation: generation, Marker: marker, Path: root.view.Path}
		ref, err = markerBinding(value, e.InstanceID, id)
		if err != nil {
			return RootEnrollment{}, err
		}
		err = e.State.Update(ctx, func(tx *store.Tx) error {
			owner, err := e.Auth.RevalidateTx(ctx, tx, p)
			if err != nil {
				return err
			}
			if owner.Role != "admin" {
				return auth.ErrForbidden
			}
			next, err := store.Encode(rootBindingKind, id, value)
			if err != nil {
				return err
			}
			next.State = "pending"
			if _, err = tx.Put(ctx, next, row.Version); err != nil {
				return err
			}
			if err = invalidateRootWork(ctx, tx, id, ref); err != nil {
				return err
			}
			audit, err := store.Encode("root_audit", modelRootAuditID(id, generation), struct {
				RootID     string
				Generation int64
				At         time.Time
				Actor      string
			}{id, generation, time.Now().UTC(), p.CredentialID})
			if err != nil {
				return err
			}
			audit.State = "enrollment_requested"
			_, err = tx.Put(ctx, audit, 0)
			return err
		})
		if err != nil {
			return RootEnrollment{}, err
		}
		e.mu.Lock()
		root.view.Available = false
		root.view.Reason = "Destination enrollment is unfinished."
		e.mu.Unlock()
		if e.rootEnrollmentFault != nil {
			if err = e.rootEnrollmentFault("pending"); err != nil {
				return RootEnrollment{}, err
			}
		}
	}
	if missing {
		file, err := root.root.OpenFile(rootMarkerName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return RootEnrollment{}, err
		}
		writeErr := func() error {
			if e.rootEnrollmentFault != nil {
				if err := e.rootEnrollmentFault("created"); err != nil {
					return err
				}
			}
			half := len(value.Marker) / 2
			if _, err := file.Write(value.Marker[:half]); err != nil {
				return err
			}
			if e.rootEnrollmentFault != nil {
				if err := e.rootEnrollmentFault("partial"); err != nil {
					return err
				}
			}
			if _, err := file.Write(value.Marker[half:]); err != nil {
				return err
			}
			return file.Sync()
		}()
		closeErr := file.Close()
		if writeErr != nil {
			return RootEnrollment{}, writeErr
		}
		if closeErr != nil {
			return RootEnrollment{}, closeErr
		}
	}
	// A resumed complete marker must be flushed too before activation.
	flushing, err := root.root.OpenFile(rootMarkerName, os.O_RDWR, 0)
	if err != nil {
		return RootEnrollment{}, err
	}
	flushErr := flushing.Sync()
	closeErr := flushing.Close()
	if flushErr != nil {
		return RootEnrollment{}, flushErr
	}
	if closeErr != nil {
		return RootEnrollment{}, closeErr
	}
	limited := false
	if directory, err := root.root.Open("."); err == nil {
		limited = directory.Sync() != nil
		_ = directory.Close()
	} else {
		limited = true
	}
	actual, err := readRootMarker(root.root)
	if err != nil || !bytes.Equal(actual, value.Marker) {
		return RootEnrollment{}, errors.New("destination marker read-back did not match; pending enrollment and marker were preserved")
	}
	current, err = os.Lstat(root.view.Path)
	if err != nil || !os.SameFile(held, current) {
		return RootEnrollment{}, errors.New("destination changed during enrollment; pending state was preserved")
	}
	if e.rootEnrollmentFault != nil {
		if err = e.rootEnrollmentFault("verified"); err != nil {
			return RootEnrollment{}, err
		}
	}
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		owner, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if owner.Role != "admin" {
			return auth.ErrForbidden
		}
		latest, err := tx.Get(ctx, rootBindingKind, id)
		if err != nil {
			return err
		}
		pending, err := store.Decode[rootBindingRecord](latest)
		if err != nil {
			return err
		}
		if latest.State != "pending" || pending.Generation != value.Generation || !bytes.Equal(pending.Marker, value.Marker) {
			return store.ErrConflict
		}
		next, err := store.Encode(rootBindingKind, id, value)
		if err != nil {
			return err
		}
		next.State = "active"
		_, err = tx.Put(ctx, next, latest.Version)
		return err
	})
	if err != nil {
		return RootEnrollment{}, err
	}
	e.mu.Lock()
	root.binding, root.marker = ref, append([]byte(nil), value.Marker...)
	root.writer = &transfer.Writer{Root: root.root, Journal: e.State, RootBinding: ref}
	root.view.Available, root.view.Reason = true, ""
	e.mu.Unlock()
	return RootEnrollment{ID: id, Path: root.view.Path, Generation: value.Generation, Resumed: resumed, DirectoryFlushLimited: limited}, nil
}

// EnrollNewRoots enrolls every reachable configured destination that has never been
// enrolled and holds no marker. Any other state (a marker from another install, an
// enrolled folder whose marker is gone) is left alone for the owner to look at.
// Like EnrollRoot it runs before the engine starts.
// A destination that qualified but could not be set up is returned in failed.
func (e *Engine) EnrollNewRoots(ctx context.Context, p auth.Principal) (done []RootEnrollment, failed map[string]error) {
	e.mu.Lock()
	ids := make([]string, 0, len(e.roots))
	handles := map[string]*os.Root{}
	for id, root := range e.roots {
		if root.root != nil {
			ids = append(ids, id)
			handles[id] = root.root
		}
	}
	e.mu.Unlock()
	sort.Strings(ids)
	failed = map[string]error{}
	for _, id := range ids {
		if _, _, _, err := e.loadRootBinding(ctx, id); !errors.Is(err, store.ErrNotFound) {
			continue
		}
		if _, err := readRootMarker(handles[id]); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if result, err := e.EnrollRoot(ctx, p, id, id, false); err == nil {
			done = append(done, result)
		} else {
			failed[id] = err
		}
	}
	return done, failed
}

func modelRootAuditID(id string, generation int64) string {
	return inputHash(struct {
		Root       string
		Generation int64
	}{id, generation})
}

// The eager sweep makes retries and Inbox state honest. Approval, dispatch and
// journal recovery independently enforce the binding; safety never relies on it.
func invalidateRootWork(ctx context.Context, tx *store.Tx, id string, nextBinding transfer.RootBinding) error {
	proposals, err := tx.Scan(ctx, store.Query{Kind: "proposal", ExcludeStates: []string{"applied", "stale", "rejected"}, Limit: 100000})
	if err != nil {
		return err
	}
	if proposals.Total > len(proposals.Items) {
		return errors.New("proposal index exceeds the supported enrollment limit")
	}
	for _, row := range proposals.Items {
		value, err := store.Decode[proposalRecord](row)
		if err != nil {
			return err
		}
		if value.Job.DestinationRootID != id || value.RootBinding == nextBinding {
			continue
		}
		if err = dropPlan(ctx, tx, row.ID); err != nil {
			return err
		}
		value.PlanDropped = true
		value.View.Status = "stale"
		value.View.StaleReason = changedRootBinding
		next, err := store.Encode("proposal", row.ID, value)
		if err != nil {
			return err
		}
		next.JobID = row.JobID
		next.State = "stale"
		if _, err = tx.Put(ctx, next, row.Version); err != nil {
			return err
		}
	}
	for _, state := range []string{"queued", "running"} {
		runs, err := tx.Scan(ctx, store.Query{Kind: "run", State: state, Limit: 100000})
		if err != nil {
			return err
		}
		if runs.Total > len(runs.Items) {
			return errors.New("run index exceeds the supported enrollment limit")
		}
		for _, row := range runs.Items {
			value, err := store.Decode[runRecord](row)
			if err != nil {
				return err
			}
			if value.DestinationRootID != id || value.RootBinding == nextBinding {
				continue
			}
			now := time.Now().UTC()
			value.View.State = "failed"
			if state == "running" {
				value.View.State = "interrupted"
			}
			value.View.Error = changedRootBinding
			value.View.FinishedAt = &now
			value.View.Progress = nil
			next, err := store.Encode("run", row.ID, value)
			if err != nil {
				return err
			}
			next.JobID = row.JobID
			next.State = value.View.State
			if _, err = tx.Put(ctx, next, row.Version); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) checkPublication(ctx context.Context, run runRecord) error {
	if _, _, _, err := e.rootWithBinding(run.DestinationRootID, &run.RootBinding); err != nil {
		return err
	}
	return e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := tx.Get(ctx, "run", run.View.ID)
		if err != nil {
			return err
		}
		current, err := store.Decode[runRecord](row)
		if err != nil {
			return err
		}
		if current.DestinationRootID != run.DestinationRootID || current.RootBinding != run.RootBinding {
			return fail("stale_proposal", changedRootBinding)
		}
		return e.dispatchAllowed(ctx, tx, current)
	})
}

// Restore only journal-owned prior bytes after an authority refusal when the
// same enrolled destination is still verified. A missing/changed marker latches
// the root and leaves all recovery material untouched for owner review.
func (e *Engine) recoverPublicationRefusal(ctx context.Context, run runRecord, writer *transfer.Writer, writeErr error) {
	if !errors.Is(writeErr, transfer.ErrPublishRefused) {
		return
	}
	if _, _, _, err := e.rootWithBinding(run.DestinationRootID, &run.RootBinding); err != nil {
		return
	}
	if failures := writer.Recover(context.WithoutCancel(ctx), run.DestinationRootID); len(failures) > 0 {
		_ = e.latchRoot(run.DestinationRootID, "Recovery files need review before this destination can run.")
	}
}
