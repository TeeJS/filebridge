// Package store persists encrypted records and optimistic revisions on one local
// SQLite database. Its OS lock is held for the whole engine lifetime.
package store

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gofrs/flock"
	_ "modernc.org/sqlite"
)

var (
	ErrNotFound         = errors.New("record not found")
	ErrConflict         = errors.New("record changed; reload before retrying")
	ErrDuplicateID      = fmt.Errorf("record ID already exists: %w", ErrConflict)
	ErrDuplicateRequest = fmt.Errorf("request was already recorded: %w", ErrConflict)
)

type Store struct {
	db   *sql.DB
	box  cipher.AEAD
	lock *flock.Flock
}
type Tx struct {
	sql   *sql.Tx
	store *Store
}

const RestorePendingFile = "restore.pending"

func CheckRestoreInterlock(directory string) error {
	if strings.HasPrefix(strings.ToLower(filepath.Base(directory)), ".restore-stage-") {
		return errors.New("private restore staging cannot be opened as an engine installation")
	}
	if _, err := os.Lstat(filepath.Join(directory, RestorePendingFile)); err == nil {
		return errors.New("restore is unfinished; preserve this directory and review it before starting an engine")
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("restore interlock could not be checked; state was not opened")
	}
	return nil
}

type Record struct {
	Kind       string
	ID         string
	Version    int64
	JobID      string
	State      string
	RequestKey string
	CreatedAt  time.Time
	Payload    json.RawMessage
}

func Encode(kind, id string, value any) (Record, error) {
	data, err := json.Marshal(value)
	return Record{Kind: kind, ID: id, Payload: data, CreatedAt: time.Now().UTC()}, err
}

func Decode[T any](record Record) (T, error) {
	var value T
	err := json.Unmarshal(record.Payload, &value)
	return value, err
}

func Open(ctx context.Context, directory string, key []byte) (_ *Store, err error) {
	return openStore(ctx, directory, key, false, nil)
}

// OpenExisting takes the same lifetime lock but cannot initialize missing state.
// The database existence check happens again after locking, closing the window
// between a caller's preflight check and opening the database.
func OpenExisting(ctx context.Context, directory string, key []byte) (*Store, error) {
	return openStore(ctx, directory, key, true, nil)
}

// OpenRestoreStaging is only for the offline restore command's new private
// staging directory. Both its marker and its parent's must match that request.
// Normal Open/OpenExisting and every engine path always refuse these markers.
func OpenRestoreStaging(ctx context.Context, directory string, key, expectedMarker []byte) (*Store, error) {
	if !strings.HasPrefix(strings.ToLower(filepath.Base(directory)), ".restore-stage-") || len(expectedMarker) == 0 || len(expectedMarker) > 4096 {
		return nil, errors.New("restore staging requires its owned request interlock")
	}
	return openStore(ctx, directory, key, true, expectedMarker)
}

func checkOpenInterlock(directory string, expected []byte) error {
	if len(expected) == 0 {
		return CheckRestoreInterlock(directory)
	}
	for _, path := range []string{filepath.Join(directory, RestorePendingFile), filepath.Join(filepath.Dir(directory), RestorePendingFile)} {
		before, err := os.Lstat(path)
		if err != nil || !before.Mode().IsRegular() || before.Size() > 4096 {
			return errors.New("restore staging interlock is missing or changed")
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		opened, statErr := file.Stat()
		data, readErr := io.ReadAll(io.LimitReader(file, 4097))
		closeErr := file.Close()
		after, afterErr := os.Lstat(path)
		if statErr != nil || readErr != nil || closeErr != nil || afterErr != nil || !after.Mode().IsRegular() || !os.SameFile(before, opened) || !os.SameFile(opened, after) || !bytes.Equal(data, expected) {
			return errors.New("restore staging interlock could not be verified")
		}
	}
	return nil
}

func openStore(ctx context.Context, directory string, key []byte, existingOnly bool, restoreMarker []byte) (_ *Store, err error) {
	if len(key) != 32 {
		return nil, errors.New("state encryption requires a 32-byte key")
	}
	directory, err = filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	if err := checkOpenInterlock(directory, restoreMarker); err != nil {
		return nil, err
	}
	base := strings.ToLower(filepath.Base(directory))
	if base == "filebridge" || base == "filebridge-dev" || base == "file-bridge" {
		return nil, errors.New("refusing a legacy FileBridge data directory; choose a separate 3.0 directory")
	}
	if existingOnly {
		info, err := os.Stat(directory)
		if err != nil || !info.IsDir() {
			return nil, errors.New("existing state directory is missing; no state was initialized")
		}
	} else {
		if err := os.MkdirAll(directory, 0700); err != nil {
			return nil, err
		}
	}
	if err := localFilesystem(directory); err != nil {
		return nil, err
	}
	for _, legacy := range []string{"jobs.json", "oauth.json"} {
		if _, err := os.Lstat(filepath.Join(directory, legacy)); err == nil {
			return nil, errors.New("legacy data found; do not initialize 3.0 over an existing installation")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if info, err := os.Lstat(filepath.Join(directory, "state.db")); err == nil {
		if !info.Mode().IsRegular() {
			return nil, errors.New("state database must be a regular file")
		}
		id, err := snapshotApplicationID(ctx, filepath.Join(directory, "state.db"))
		if err != nil {
			return nil, errors.New("state database header could not be read")
		}
		if id == BackupApplicationID && len(restoreMarker) == 0 {
			return nil, errors.New("this is an inert state backup; use state-restore before serving it")
		}
		if id != 0 && id != BackupApplicationID {
			return nil, errors.New("state belongs to an unsupported application")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	lock := flock.New(filepath.Join(directory, "engine.lock"))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, errors.New("another FileBridge engine owns this data directory")
	}
	s := &Store{lock: lock}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	if err := checkOpenInterlock(directory, restoreMarker); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	s.box, err = cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(directory, "state.db")
	info, err := os.Lstat(file)
	fresh := errors.Is(err, os.ErrNotExist)
	if err != nil && !fresh {
		return nil, err
	}
	if fresh && existingOnly {
		return nil, errors.New("existing database is missing; no empty-state replacement was created")
	}
	if !fresh && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return nil, errors.New("state database must be a regular local file")
	}
	if fresh {
		f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	p := filepath.ToSlash(file)
	if runtime.GOOS == "windows" {
		p = "/" + p
	}
	query := url.Values{"_pragma": {"foreign_keys(1)", "busy_timeout(5000)", "journal_mode(WAL)", "synchronous(FULL)"}, "_txlock": {"immediate"}}
	dsn := (&url.URL{Scheme: "file", Path: p, RawQuery: query.Encode()}).String()
	s.db, err = sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	s.db.SetMaxOpenConns(1)
	s.db.SetMaxIdleConns(1)
	if err := s.db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("state database could not be opened; existing data retained: %w", err)
	}
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return nil, err
	}
	if (version > 1 || (!fresh && version == 0)) && !(len(restoreMarker) > 0 && version == backupSchemaMarker) {
		return nil, errors.New("unsupported or uninitialized existing database; no empty-state fallback")
	}
	var applicationID int
	if err := s.db.QueryRowContext(ctx, "PRAGMA application_id").Scan(&applicationID); err != nil {
		return nil, err
	}
	if applicationID != 0 && (applicationID != BackupApplicationID || len(restoreMarker) == 0) {
		return nil, errors.New("inert backup or unsupported state; use state-restore")
	}
	if (applicationID == BackupApplicationID) != (version == backupSchemaMarker) {
		return nil, errors.New("state archive markers do not match")
	}
	if fresh {
		err = s.Update(ctx, func(tx *Tx) error {
			_, err := tx.sql.ExecContext(ctx, `CREATE TABLE records (
 seq INTEGER PRIMARY KEY, kind TEXT NOT NULL, id TEXT NOT NULL, version INTEGER NOT NULL,
 job_id TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT '', request_key TEXT,
 created_at TEXT NOT NULL, payload BLOB NOT NULL,
 UNIQUE(kind,id), UNIQUE(kind,request_key));
 CREATE INDEX records_query ON records(kind,state,seq);
 CREATE INDEX records_job ON records(kind,job_id,seq);
 PRAGMA user_version=1;`)
			if err != nil {
				return err
			}
			r, _ := Encode("internal", "key-check", map[string]string{"value": "FileBridge 3 state"})
			_, err = tx.Put(ctx, r, 0)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	if _, err := s.Get(ctx, "internal", "key-check"); err != nil {
		return nil, errors.New("state key is missing, incorrect, or database is damaged; scheduling is disabled")
	}
	return s, nil
}

func (s *Store) Close() error {
	var err error
	if s.db != nil {
		err = s.db.Close()
		s.db = nil
	}
	if s.lock != nil {
		if unlockErr := s.lock.Unlock(); err == nil {
			err = unlockErr
		}
		s.lock = nil
	}
	return err
}

func (s *Store) seal(kind, id string, data []byte) ([]byte, error) {
	if len(data) > 64<<20 {
		return nil, errors.New("record exceeds the supported size")
	}
	nonce := make([]byte, s.box.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return s.box.Seal(nonce, nonce, data, []byte(kind+"\x00"+id)), nil
}
func (s *Store) open(kind, id string, data []byte) ([]byte, error) {
	n := s.box.NonceSize()
	if len(data) < n {
		return nil, errors.New("invalid encrypted record")
	}
	plain, err := s.box.Open(nil, data[:n], data[n:], []byte(kind+"\x00"+id))
	if err != nil {
		return nil, errors.New("record could not be decrypted; key or state is invalid")
	}
	return plain, nil
}

// Update owns the store's sole connection until commit. The callback must use
// only Tx.Get/Scan/ByRequest/Put, never Store.Get/Scan/ByRequest (which would wait
// for that same connection). Do provider/network work before opening a transaction.
func (s *Store) Update(ctx context.Context, apply func(*Tx) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := apply(&Tx{sql: tx, store: s}); err != nil {
		return err
	}
	return tx.Commit()
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) get(ctx context.Context, q queryer, kind, id string) (Record, error) {
	r := Record{Kind: kind, ID: id}
	var created string
	var encrypted []byte
	err := q.QueryRowContext(ctx, `SELECT version,job_id,state,COALESCE(request_key,''),created_at,payload FROM records WHERE kind=? AND id=?`, kind, id).Scan(&r.Version, &r.JobID, &r.State, &r.RequestKey, &created, &encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	r.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return r, err
	}
	r.Payload, err = s.open(kind, id, encrypted)
	return r, err
}
func (s *Store) Get(ctx context.Context, kind, id string) (Record, error) {
	return s.get(ctx, s.db, kind, id)
}
func (t *Tx) Get(ctx context.Context, kind, id string) (Record, error) {
	return t.store.get(ctx, t.sql, kind, id)
}

// Delete is reserved for expiring private control state and retention. Historical
// jobs/runs use explicit retained tombstones rather than this operation.
func (t *Tx) Delete(ctx context.Context, kind, id string, expected int64) error {
	result, err := t.sql.ExecContext(ctx, "DELETE FROM records WHERE kind=? AND id=? AND version=?", kind, id, expected)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

func (t *Tx) Put(ctx context.Context, r Record, expected int64) (int64, error) {
	if r.Kind == "" || r.ID == "" || !json.Valid(r.Payload) {
		return 0, errors.New("invalid state record")
	}
	encrypted, err := t.store.seal(r.Kind, r.ID, r.Payload)
	if err != nil {
		return 0, err
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	var result sql.Result
	if expected == 0 {
		var requestKey any
		if r.RequestKey != "" {
			requestKey = r.RequestKey
		}
		result, err = t.sql.ExecContext(ctx, `INSERT INTO records(kind,id,version,job_id,state,request_key,created_at,payload) VALUES(?,?,1,?,?,?,?,?)`, r.Kind, r.ID, r.JobID, r.State, requestKey, r.CreatedAt.Format(time.RFC3339Nano), encrypted)
	} else {
		result, err = t.sql.ExecContext(ctx, `UPDATE records SET version=version+1,job_id=?,state=?,payload=? WHERE kind=? AND id=? AND version=?`, r.JobID, r.State, encrypted, r.Kind, r.ID, expected)
	}
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			if strings.Contains(err.Error(), "records.request_key") {
				return 0, ErrDuplicateRequest
			}
			return 0, ErrDuplicateID
		}
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n != 1 {
		return 0, ErrConflict
	}
	return expected + 1, nil
}

type Query struct {
	Kind, JobID, State string
	ExcludeStates      []string
	Offset, Limit      int
}
type Result struct {
	Items []Record
	Total int
}
type rowsQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) scan(ctx context.Context, q rowsQueryer, filter Query) (Result, error) {
	out := Result{Items: []Record{}}
	where := "kind=?"
	args := []any{filter.Kind}
	if filter.JobID != "" {
		where += " AND job_id=?"
		args = append(args, filter.JobID)
	}
	if filter.State != "" {
		where += " AND state=?"
		args = append(args, filter.State)
	}
	for _, state := range filter.ExcludeStates {
		where += " AND state<>?"
		args = append(args, state)
	}
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM records WHERE "+where, args...).Scan(&out.Total); err != nil {
		return out, err
	}
	if filter.Limit <= 0 {
		filter.Limit = 50
	}
	if filter.Limit > 100000 {
		filter.Limit = 100000
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	args = append(args, filter.Limit, filter.Offset)
	rows, err := q.QueryContext(ctx, "SELECT kind,id,version,job_id,state,COALESCE(request_key,''),created_at,payload FROM records WHERE "+where+" ORDER BY seq DESC LIMIT ? OFFSET ?", args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Record
		var created string
		var encrypted []byte
		if err := rows.Scan(&r.Kind, &r.ID, &r.Version, &r.JobID, &r.State, &r.RequestKey, &created, &encrypted); err != nil {
			return out, err
		}
		r.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return out, err
		}
		r.Payload, err = s.open(r.Kind, r.ID, encrypted)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, r)
	}
	return out, rows.Err()
}
func (s *Store) Scan(ctx context.Context, q Query) (Result, error) { return s.scan(ctx, s.db, q) }
func (t *Tx) Scan(ctx context.Context, q Query) (Result, error)    { return t.store.scan(ctx, t.sql, q) }

func (s *Store) byRequest(ctx context.Context, q queryer, kind, key string) (Record, error) {
	var id string
	if err := q.QueryRowContext(ctx, "SELECT id FROM records WHERE kind=? AND request_key=?", kind, key).Scan(&id); errors.Is(err, sql.ErrNoRows) {
		return Record{}, ErrNotFound
	} else if err != nil {
		return Record{}, err
	}
	return s.get(ctx, q, kind, id)
}
func (s *Store) ByRequest(ctx context.Context, kind, key string) (Record, error) {
	return s.byRequest(ctx, s.db, kind, key)
}
func (t *Tx) ByRequest(ctx context.Context, kind, key string) (Record, error) {
	return t.store.byRequest(ctx, t.sql, kind, key)
}
