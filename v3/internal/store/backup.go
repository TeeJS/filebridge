package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// snapshotSchema is the newest database layout this build can read.
const snapshotSchema = 1

// FB3B marks a backup as inert even when its file is copied into another folder.
// Only a committed offline authority reset can return it to application_id zero.
const BackupApplicationID = 0x46423342

// A non-live schema marker also makes older 3.0 builds refuse an archive.
const backupSchemaMarker = BackupApplicationID

// snapshotCompanions are the files SQLite keeps beside a database that is, or was,
// in use. A snapshot is one finished file; any of these beside it means it is not.
var snapshotCompanions = []string{"-wal", "-shm", "-journal"}

// snapshotVerifyHook is a test seam. It runs after SQLite has read the snapshot and
// before the final identity and content checks. It is nil outside tests.
var snapshotVerifyHook func(target string)

// SnapshotInfo describes a snapshot that was read completely and found sound.
type SnapshotInfo struct {
	InstanceID  string
	InertBackup bool
	Bytes       int64
	SHA256      string
	Schema      int
	Records     int
	// ByKind counts records per kind. It holds no record content.
	ByKind map[string]int

	// DirectoryFlushLimited is set by Snapshot when the snapshot's directory could
	// not be flushed. The file's content was flushed and read back, but its name
	// may not survive a power loss. This is a limit of the file system that the
	// caller must report; the read-back does not cure it.
	DirectoryFlushLimited bool
}

func snapshotURL(target string, query url.Values) string {
	p := filepath.ToSlash(target)
	if runtime.GOOS == "windows" {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p, RawQuery: query.Encode()}).String()
}

func snapshotApplicationID(ctx context.Context, target string) (int, error) {
	db, err := sql.Open("sqlite", snapshotURL(target, url.Values{"mode": {"ro"}, "immutable": {"1"}, "_pragma": {"query_only(1)"}}))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var id int
	err = db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&id)
	return id, err
}

// BackupSnapshot produces an inert archive file; Snapshot alone is also used for
// the live, reset database produced at the end of a restore.
func (s *Store) BackupSnapshot(ctx context.Context, newFile string) (SnapshotInfo, error) {
	if s == nil || s.db == nil || s.box == nil {
		return SnapshotInfo{}, errors.New("backup snapshot requires an open store")
	}
	target, err := filepath.Abs(newFile)
	if err != nil {
		return SnapshotInfo{}, err
	}
	if err = noCompanions(target); err != nil {
		return SnapshotInfo{}, err
	}
	// Reserve an empty final name. Complete, unreset bytes are never written to
	// that name: stamp a private preparing file first, then copy its inert header
	// and bytes. Interrupted/unknown outputs are preserved, never repaired.
	reserved, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return SnapshotInfo{}, err
	}
	defer reserved.Close()
	reservedInfo, err := reserved.Stat()
	if err != nil {
		return SnapshotInfo{}, err
	}
	nonce := make([]byte, 16)
	if _, err = rand.Read(nonce); err != nil {
		return SnapshotInfo{}, err
	}
	preparing := filepath.Join(filepath.Dir(target), ".backup-preparing-"+hex.EncodeToString(nonce)+".db")
	initial, err := s.Snapshot(ctx, preparing)
	if err != nil {
		return SnapshotInfo{}, err
	}
	before, err := plainFile(preparing)
	if err != nil {
		return SnapshotInfo{}, err
	}
	db, err := sql.Open("sqlite", snapshotURL(preparing, url.Values{"mode": {"rw"}, "_pragma": {"journal_mode(DELETE)", "synchronous(FULL)"}}))
	if err != nil {
		return SnapshotInfo{}, err
	}
	stampErr := func() error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id=%d", BackupApplicationID)); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", backupSchemaMarker)); err != nil {
			return err
		}
		return tx.Commit()
	}()
	closeErr := db.Close()
	if stampErr != nil || closeErr != nil {
		return SnapshotInfo{}, errors.New("backup stamp could not be committed; output was preserved")
	}
	named, err := plainFile(preparing)
	if err != nil || !os.SameFile(before, named) {
		return SnapshotInfo{}, errors.New("backup preparation changed while stamping; output was preserved")
	}
	file, err := os.OpenFile(preparing, os.O_RDWR, 0)
	if err != nil {
		return SnapshotInfo{}, err
	}
	opened, statErr := file.Stat()
	if statErr != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		file.Close()
		return SnapshotInfo{}, errors.New("backup preparation changed while opening for flush")
	}
	flushErr, fileCloseErr := file.Sync(), file.Close()
	if flushErr != nil || fileCloseErr != nil {
		return SnapshotInfo{}, errors.New("backup stamp could not be flushed; output was preserved")
	}
	inert, err := verifySnapshot(ctx, preparing, s.box)
	if err != nil || !inert.InertBackup {
		return SnapshotInfo{}, errors.New("backup preparation failed read-back; output was preserved")
	}
	input, inputInfo, err := openPlain(preparing)
	if err != nil {
		return SnapshotInfo{}, err
	}
	if !os.SameFile(before, inputInfo) {
		input.Close()
		return SnapshotInfo{}, errors.New("backup preparation identity changed")
	}
	n, copyErr := io.CopyBuffer(reserved, snapshotContextReader{ctx, input}, make([]byte, 1<<20))
	input.Close()
	if copyErr == nil {
		copyErr = reserved.Sync()
	}
	reservedCloseErr := reserved.Close()
	if copyErr != nil || reservedCloseErr != nil || n != inert.Bytes {
		return SnapshotInfo{}, errors.New("inert backup copy failed; partial output was preserved")
	}
	finalInfo, err := plainFile(target)
	if err != nil || !os.SameFile(reservedInfo, finalInfo) {
		return SnapshotInfo{}, errors.New("backup output identity changed")
	}
	info, err := verifySnapshot(ctx, target, s.box)
	if err != nil || !info.InertBackup || info.SHA256 != inert.SHA256 {
		return SnapshotInfo{}, errors.New("inert backup failed final read-back; output was preserved")
	}
	cleanup, err := plainFile(preparing)
	if err != nil || !os.SameFile(before, cleanup) {
		return SnapshotInfo{}, errors.New("backup preparation was replaced; unknown output was preserved")
	}
	if err = os.Remove(preparing); err != nil {
		return SnapshotInfo{}, errors.New("owned backup preparation could not be removed; output was preserved")
	}
	limited := true
	if dir, err := os.Open(filepath.Dir(target)); err == nil {
		limited = dir.Sync() != nil
		dir.Close()
	}
	info.DirectoryFlushLimited = limited || initial.DirectoryFlushLimited
	return info, nil
}

type snapshotContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r snapshotContextReader) Read(value []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(value)
}

// ActivateRestoredSnapshot participates in the same transaction as all authority
// invalidation. Rolling that transaction back keeps the backup file inert.
func (t *Tx) ActivateRestoredSnapshot(ctx context.Context) error {
	var id, version int
	if err := t.sql.QueryRowContext(ctx, "PRAGMA application_id").Scan(&id); err != nil {
		return err
	}
	if err := t.sql.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if id != BackupApplicationID || version != backupSchemaMarker {
		return errors.New("activation requires both inert archive markers")
	}
	if _, err := t.sql.ExecContext(ctx, "PRAGMA application_id=0"); err != nil {
		return err
	}
	_, err := t.sql.ExecContext(ctx, "PRAGMA user_version=1")
	return err
}

// Snapshot writes a consistent copy of the whole state into newFile, which must not
// exist. SQLite itself produces the copy (VACUUM INTO), so it holds exactly the
// committed state, in one file, whatever is still in the write-ahead log. The copy
// is flushed and then read back completely with this store's key before Snapshot
// returns. The secrets stay where they are: a snapshot is as unreadable without the
// key file as the state database is.
//
// Snapshot never removes or replaces anything. When it fails after it has created
// newFile, the partial or unverified file stays where it is for the owner to look
// at, and the name cannot be used for another snapshot until the owner removes it.
func (s *Store) Snapshot(ctx context.Context, newFile string) (SnapshotInfo, error) {
	if s == nil || s.db == nil || s.box == nil {
		return SnapshotInfo{}, errors.New("snapshot requires an open store")
	}
	target, err := filepath.Abs(newFile)
	if err != nil {
		return SnapshotInfo{}, err
	}
	parent, err := os.Stat(filepath.Dir(target))
	if err != nil || !parent.IsDir() {
		return SnapshotInfo{}, errors.New("snapshot directory does not exist; it is never created here")
	}
	if err := noCompanions(target); err != nil {
		return SnapshotInfo{}, err
	}
	// Reserve the name exclusively. VACUUM INTO accepts an empty file and refuses
	// anything else, so no existing content can be replaced, by us or by SQLite.
	reserved, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return SnapshotInfo{}, fmt.Errorf("snapshot file must be new: %w", err)
	}
	if err := reserved.Close(); err != nil {
		return SnapshotInfo{}, fmt.Errorf("snapshot file could not be prepared; it was left in place: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", target); err != nil {
		return SnapshotInfo{}, fmt.Errorf("write snapshot; the unfinished file was left in place: %w", err)
	}
	file, err := os.OpenFile(target, os.O_RDWR, 0)
	if err != nil {
		return SnapshotInfo{}, fmt.Errorf("flush snapshot; the unverified file was left in place: %w", err)
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	if syncErr != nil || closeErr != nil {
		return SnapshotInfo{}, fmt.Errorf("flush snapshot; the unverified file was left in place: %w", errors.Join(syncErr, closeErr))
	}
	limited := true
	if dir, err := os.Open(filepath.Dir(target)); err == nil {
		limited = dir.Sync() != nil
		dir.Close()
	}
	info, err := verifySnapshot(ctx, target, s.box)
	if err != nil {
		return SnapshotInfo{}, fmt.Errorf("snapshot failed its read-back and was left in place: %w", err)
	}
	info.DirectoryFlushLimited = limited
	return info, nil
}

// VerifySnapshot reads a snapshot completely without changing it or anything beside
// it: no lock file, no write-ahead log, no temporary copy. It refuses a file that is
// not a plain file, one with SQLite companion files beside it, a newer or
// uninitialized layout, a database that fails SQLite's integrity check, any record
// that the key does not decrypt or that the store could not read back after a
// restore, and a file that was replaced or changed while it was being read.
func VerifySnapshot(ctx context.Context, file string, key []byte) (SnapshotInfo, error) {
	return VisitSnapshot(ctx, file, key, nil)
}

// VisitSnapshot exposes decrypted records only to an offline caller. Treat all
// visited values as provisional until the complete verification returns nil.
// It has the same read-only and identity checks as VerifySnapshot.
func VisitSnapshot(ctx context.Context, file string, key []byte, visit func(Record) error) (SnapshotInfo, error) {
	if len(key) != 32 {
		return SnapshotInfo{}, errors.New("state encryption requires a 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return SnapshotInfo{}, err
	}
	box, err := cipher.NewGCM(block)
	if err != nil {
		return SnapshotInfo{}, err
	}
	target, err := filepath.Abs(file)
	if err != nil {
		return SnapshotInfo{}, err
	}
	return verifySnapshot(ctx, target, box, visit)
}

func noCompanions(target string) error {
	for _, suffix := range snapshotCompanions {
		if _, err := os.Lstat(target + suffix); err == nil {
			return errors.New("SQLite companion files exist beside the snapshot; it is not a finished copy")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// plainFile reports the name's own entry and refuses anything but a regular file.
// It does not follow a link.
func plainFile(target string) (os.FileInfo, error) {
	info, err := os.Lstat(target)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("snapshot must be a regular file, not a link or directory")
	}
	return info, nil
}

// openPlain opens the name for reading and proves that the open file is the plain
// file the name stands for, not something a link led to or that was swapped in.
func openPlain(target string) (*os.File, os.FileInfo, error) {
	named, err := plainFile(target)
	if err != nil {
		return nil, nil, err
	}
	handle, err := os.Open(target)
	if err != nil {
		return nil, nil, err
	}
	opened, err := handle.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(named, opened) {
		handle.Close()
		return nil, nil, errors.New("snapshot changed while it was being opened")
	}
	return handle, opened, nil
}

func verifySnapshot(ctx context.Context, target string, box cipher.AEAD, visit ...func(Record) error) (SnapshotInfo, error) {
	if err := noCompanions(target); err != nil {
		return SnapshotInfo{}, err
	}
	// The handle stays open for the whole verification. It pins the file that was
	// checked first, so that a replacement of the name and a change of the content
	// can both be told apart from the original afterwards.
	handle, before, err := openPlain(target)
	if err != nil {
		return SnapshotInfo{}, err
	}
	defer handle.Close()
	out := SnapshotInfo{Bytes: before.Size()}
	if out.SHA256, err = handleSHA256(ctx, handle); err != nil {
		return SnapshotInfo{}, err
	}
	p := filepath.ToSlash(target)
	if runtime.GOOS == "windows" {
		p = "/" + p
	}
	// immutable: SQLite takes no lock and creates no -wal or -shm. mode=ro and
	// query_only: nothing can be written through this connection.
	query := url.Values{"mode": {"ro"}, "immutable": {"1"}, "_pragma": {"query_only(1)"}}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: p, RawQuery: query.Encode()}).String())
	if err != nil {
		return SnapshotInfo{}, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	err = readSnapshot(ctx, db, box, &out, visit...)
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return SnapshotInfo{}, err
	}
	if snapshotVerifyHook != nil {
		snapshotVerifyHook(target)
	}
	// What SQLite read must be what was hashed: the name must still stand for the
	// pinned file, as a plain file, and that file's bytes must hash the same again.
	// Size and time alone would miss a same-size replacement.
	named, err := plainFile(target)
	if err != nil {
		return SnapshotInfo{}, err
	}
	pinned, err := handle.Stat()
	if err != nil {
		return SnapshotInfo{}, err
	}
	if !os.SameFile(before, named) || !os.SameFile(before, pinned) || named.Size() != before.Size() || !named.ModTime().Equal(before.ModTime()) {
		return SnapshotInfo{}, errors.New("snapshot was replaced or changed while it was being verified")
	}
	again, err := handleSHA256(ctx, handle)
	if err != nil {
		return SnapshotInfo{}, err
	}
	if again != out.SHA256 {
		return SnapshotInfo{}, errors.New("snapshot content changed while it was being verified")
	}
	if err := noCompanions(target); err != nil {
		return SnapshotInfo{}, err
	}
	return out, nil
}

func readSnapshot(ctx context.Context, db *sql.DB, box cipher.AEAD, out *SnapshotInfo, visit ...func(Record) error) error {
	var applicationID int
	if err := db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&applicationID); err != nil {
		return errors.New("snapshot application identifier could not be read")
	}
	if applicationID != 0 && applicationID != BackupApplicationID {
		return errors.New("snapshot belongs to an unsupported application")
	}
	out.InertBackup = applicationID == BackupApplicationID
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&out.Schema); err != nil {
		return errors.New("snapshot is not a readable state database")
	}
	if out.InertBackup {
		if out.Schema != backupSchemaMarker {
			return errors.New("backup archive has an invalid schema marker")
		}
		out.Schema = snapshotSchema
	}
	if out.Schema > snapshotSchema {
		return errors.New("snapshot was written by a newer FileBridge; it is not read by this version")
	}
	if out.Schema != snapshotSchema {
		return errors.New("snapshot is not an initialized state database")
	}
	checks, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return errors.New("snapshot integrity could not be checked")
	}
	lines := 0
	sound := true
	for checks.Next() {
		var line string
		if err := checks.Scan(&line); err != nil {
			checks.Close()
			return errors.New("snapshot integrity could not be checked")
		}
		lines++
		if line != "ok" {
			sound = false
		}
	}
	if err := errors.Join(checks.Err(), checks.Close()); err != nil {
		return errors.New("snapshot integrity could not be checked")
	}
	if lines != 1 || !sound {
		return errors.New("snapshot is damaged; SQLite's integrity check failed")
	}
	// Every record is read the way the store reads it after a restore: all of the
	// columns the store selects and indexes by must be there and well formed, and
	// the payload must decrypt under its own kind and ID. A snapshot that opens but
	// holds one record the store cannot get back would restore into a broken state.
	reader := &Store{box: box}
	rows, err := db.QueryContext(ctx, "SELECT seq,kind,id,version,job_id,state,request_key,created_at,payload FROM records ORDER BY seq")
	if err != nil {
		return errors.New("snapshot does not have the state record layout")
	}
	defer rows.Close()
	out.ByKind = map[string]int{}
	identities := map[string]bool{}
	requests := map[string]bool{}
	keyChecked := false
	for rows.Next() {
		var seq, version sql.NullInt64
		var kind, id, jobID, state, requestKey, created sql.NullString
		var encrypted []byte
		if err := rows.Scan(&seq, &kind, &id, &version, &jobID, &state, &requestKey, &created, &encrypted); err != nil {
			return errors.New("snapshot has an unreadable record")
		}
		if !seq.Valid || !kind.Valid || kind.String == "" || !id.Valid || id.String == "" || !jobID.Valid || !state.Valid || !created.Valid || encrypted == nil {
			return errors.New("a snapshot record is missing a required field")
		}
		if !version.Valid || version.Int64 < 1 {
			return errors.New("a snapshot record has an invalid version")
		}
		if _, err := time.Parse(time.RFC3339Nano, created.String); err != nil {
			return errors.New("a snapshot record has an invalid creation time")
		}
		identity := kind.String + "\x00" + id.String
		if identities[identity] {
			return errors.New("snapshot holds the same record twice")
		}
		identities[identity] = true
		if requestKey.Valid {
			request := kind.String + "\x00" + requestKey.String
			if requests[request] {
				return errors.New("snapshot holds the same request twice")
			}
			requests[request] = true
		}
		plain, err := reader.open(kind.String, id.String, encrypted)
		if err != nil {
			return errors.New("a snapshot record could not be decrypted; the key is wrong or the snapshot is damaged")
		}
		if !json.Valid(plain) {
			return errors.New("a snapshot record is not valid state")
		}
		if len(visit) > 0 && visit[0] != nil {
			createdAt, _ := time.Parse(time.RFC3339Nano, created.String)
			if err := visit[0](Record{Kind: kind.String, ID: id.String, Version: version.Int64, JobID: jobID.String, State: state.String, RequestKey: requestKey.String, CreatedAt: createdAt, Payload: plain}); err != nil {
				return err
			}
		}
		if kind.String == "internal" && id.String == "key-check" {
			keyChecked = true
		}
		if kind.String == "settings" && id.String == "main" {
			var identity struct{ InstanceID string }
			if err := json.Unmarshal(plain, &identity); err != nil {
				return errors.New("snapshot installation settings are not readable")
			}
			out.InstanceID = identity.InstanceID
		}
		out.Records++
		out.ByKind[kind.String]++
	}
	if err := rows.Err(); err != nil {
		return errors.New("snapshot has an unreadable record")
	}
	if !keyChecked {
		return errors.New("snapshot has no key check; it is not a FileBridge 3 state database")
	}
	return nil
}

// handleSHA256 hashes the whole open file from its start, whatever was read before.
func handleSHA256(ctx context.Context, file *os.File) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	hash := sha256.New()
	buffer := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := file.Read(buffer)
		hash.Write(buffer[:n])
		if errors.Is(err, io.EOF) {
			return hex.EncodeToString(hash.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}
