package store

import (
	"context"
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
		r.State, r.JobID = intent.State, intent.RunID
		if old.Version != 0 {
			r.CreatedAt = old.CreatedAt
		}
		_, err = tx.Put(ctx, r, old.Version)
		return err
	})
}

func (s *Store) Pending(ctx context.Context) ([]transfer.Intent, error) {
	result, err := s.Scan(ctx, Query{Kind: "intent", ExcludeStates: []string{"cleaned", "needs_review"}, Limit: 100000})
	if err != nil {
		return nil, err
	}
	out := make([]transfer.Intent, 0, len(result.Items))
	for _, record := range result.Items {
		value, err := Decode[transfer.Intent](record)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}
