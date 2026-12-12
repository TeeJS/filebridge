package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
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
)

// snapshotSchema is the newest database layout this build can read.
const snapshotSchema = 1

// snapshotCompanions are the files SQLite keeps beside a database that is, or was,
// in use. A snapshot is one finished file; any of these beside it means it is not.
var snapshotCompanions = []string{"-wal", "-shm", "-journal"}

// SnapshotInfo describes a snapshot that was read completely and found sound.
type SnapshotInfo struct {
	Bytes   int64
	SHA256  string
	Schema  int
	Records int
	// ByKind counts records per kind. It holds no record content.
	ByKind map[string]int
}

// Snapshot writes a consistent copy of the whole state into newFile, which must not
// exist. SQLite itself produces the copy (VACUUM INTO), so it holds exactly the
// committed state, in one file, whatever is still in the write-ahead log. The copy
// is flushed and then read back completely with this store's key before Snapshot
// returns. The secrets stay where they are: a snapshot is as unreadable without the
// key file as the state database is.
//
// On any failure the file this call created is removed again; nothing else is
// ever removed or replaced.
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
		os.Remove(target)
		return SnapshotInfo{}, err
	}
	info, err := s.fillSnapshot(ctx, target)
	if err != nil {
		os.Remove(target)
		return SnapshotInfo{}, err
	}
	return info, nil
}

func (s *Store) fillSnapshot(ctx context.Context, target string) (SnapshotInfo, error) {
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", target); err != nil {
		return SnapshotInfo{}, fmt.Errorf("write snapshot: %w", err)
	}
	file, err := os.OpenFile(target, os.O_RDWR, 0)
	if err != nil {
		return SnapshotInfo{}, err
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	if syncErr != nil {
		return SnapshotInfo{}, fmt.Errorf("flush snapshot: %w", syncErr)
	}
	if closeErr != nil {
		return SnapshotInfo{}, closeErr
	}
	// Not every file system can flush a directory; the read-back below is the proof.
	if dir, err := os.Open(filepath.Dir(target)); err == nil {
		_ = dir.Sync()
		dir.Close()
	}
	info, err := verifySnapshot(ctx, target, s.box)
	if err != nil {
		return SnapshotInfo{}, fmt.Errorf("snapshot failed its read-back: %w", err)
	}
	return info, nil
}

// VerifySnapshot reads a snapshot completely without changing it or anything beside
// it: no lock file, no write-ahead log, no temporary copy. It refuses a file that is
// not a plain file, one with SQLite companion files beside it, a newer or
// uninitialized layout, a database that fails SQLite's integrity check, and any
// record that the key does not decrypt.
func VerifySnapshot(ctx context.Context, file string, key []byte) (SnapshotInfo, error) {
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
	return verifySnapshot(ctx, target, box)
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

func verifySnapshot(ctx context.Context, target string, box cipher.AEAD) (out SnapshotInfo, err error) {
	before, err := plainFile(target)
	if err != nil {
		return out, err
	}
	if err := noCompanions(target); err != nil {
		return out, err
	}
	out.Bytes = before.Size()
	if out.SHA256, err = fileSHA256(ctx, target); err != nil {
		return out, err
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
		return out, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	err = readSnapshot(ctx, db, box, &out)
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return SnapshotInfo{}, err
	}
	// Reading must have left the file and its surroundings exactly as they were.
	after, err := plainFile(target)
	if err != nil {
		return SnapshotInfo{}, err
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return SnapshotInfo{}, errors.New("snapshot changed while it was being verified")
	}
	if err := noCompanions(target); err != nil {
		return SnapshotInfo{}, err
	}
	return out, nil
}

func readSnapshot(ctx context.Context, db *sql.DB, box cipher.AEAD, out *SnapshotInfo) error {
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&out.Schema); err != nil {
		return errors.New("snapshot is not a readable state database")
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
	// Every record must decrypt, not only the key check: a snapshot that opens but
	// holds records sealed with another key would restore into a broken state.
	reader := &Store{box: box}
	rows, err := db.QueryContext(ctx, "SELECT kind,id,payload FROM records ORDER BY seq")
	if err != nil {
		return errors.New("snapshot has no readable records")
	}
	defer rows.Close()
	out.ByKind = map[string]int{}
	keyChecked := false
	for rows.Next() {
		var kind, id string
		var encrypted []byte
		if err := rows.Scan(&kind, &id, &encrypted); err != nil {
			return errors.New("snapshot has an unreadable record")
		}
		plain, err := reader.open(kind, id, encrypted)
		if err != nil {
			return errors.New("a snapshot record could not be decrypted; the key is wrong or the snapshot is damaged")
		}
		if !json.Valid(plain) {
			return errors.New("a snapshot record is not valid state")
		}
		if kind == "internal" && id == "key-check" {
			keyChecked = true
		}
		out.Records++
		out.ByKind[kind]++
	}
	if err := rows.Err(); err != nil {
		return errors.New("snapshot has an unreadable record")
	}
	if !keyChecked {
		return errors.New("snapshot has no key check; it is not a FileBridge 3 state database")
	}
	return nil
}

func fileSHA256(ctx context.Context, target string) (string, error) {
	file, err := os.Open(target)
	if err != nil {
		return "", err
	}
	defer file.Close()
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
