package store

import (
	"context"
	"time"

	"ferry/internal/codeview"

	"github.com/jackc/pgx/v5"
)

// SavedCode is a code comparison with who saved it.
type SavedCode struct {
	codeview.Comparison
	SavedBy string    `json:"saved_by"`
	SavedAt time.Time `json:"saved_at"`
}

// SaveCode replaces the code comparison of a migration.
func (s *Store) SaveCode(ctx context.Context, project, id string, c codeview.Comparison, actor string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO code_comparisons (migration_id, data, saved_by) VALUES ($1,$2,$3)
			ON CONFLICT (migration_id) DO UPDATE SET data=excluded.data, saved_by=excluded.saved_by, saved_at=now()`, id, c, actor); err != nil {
			return translate(err)
		}
		return audit(ctx, tx, project, &id, actor, "code.saved", map[string]any{"code": c.Code})
	})
}

// Code returns ErrNotFound if nobody saved one.
func (s *Store) Code(ctx context.Context, id string) (c SavedCode, err error) {
	err = s.db.QueryRow(ctx, `SELECT data, saved_by, saved_at FROM code_comparisons WHERE migration_id=$1`, id).Scan(&c.Comparison, &c.SavedBy, &c.SavedAt)
	return c, translate(err)
}
