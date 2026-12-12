package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/TeeJS/filebridge/v3/internal/transfer"
)

// Put implements transfer.Journal with a durable SQLite transaction per intent
// transition. Payload encryption protects fault text and destination paths.
func (s *Store) Put(ctx context.Context, intent transfer.Intent) error {
	return s.Update(ctx, func(tx *Tx) error {
		old, err := tx.Get(ctx, "intent", intent.ID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		r, err := Encode("intent", intent.ID, intent)
		if err != nil {
			return err
		}
		// For kind=intent this generic scope column is the owning RUN id.
		// Run/proposal records use the job id; callers must not mix kind scopes.
		r.State, r.JobID = intent.State, intent.RunID
		if old.Version != 0 {
			r.CreatedAt = old.CreatedAt
		}
		_, err = tx.Put(ctx, r, old.Version)
		return err
	})
}

func (s *Store) Pending(ctx context.Context) ([]transfer.Intent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,payload FROM records WHERE kind='intent' AND state NOT IN ('cleaned','needs_review','reviewed') ORDER BY seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []transfer.Intent{}
	for rows.Next() {
		var id string
		var encrypted []byte
		if err := rows.Scan(&id, &encrypted); err != nil {
			return nil, err
		}
		data, err := s.open("intent", id, encrypted)
		if err != nil {
			return nil, err
		}
		var value transfer.Intent
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}
