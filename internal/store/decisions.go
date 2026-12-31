package store

import (
	"context"

	"ferry/internal/migration"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// maxMoments covers more than a month, because old phases are recorded rarely.
const maxMoments = 5000

type execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func saveMoment(ctx context.Context, q execer, id string, o migration.Moment) error {
	_, err := q.Exec(ctx, `INSERT INTO decisions (migration_id, at, state, observation, decision) VALUES ($1,$2,$3,$4,$5)`,
		id, o.At, o.State, o.Observation, o.Decision)
	return err
}

// SaveMoment records a decision to stay.
func (s *Store) SaveMoment(ctx context.Context, id string, o migration.Moment) error {
	return saveMoment(ctx, s.db, id, o)
}

// MomentGuard records a decision together with the change that it makes.
func MomentGuard(id string, o migration.Moment) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error { return saveMoment(ctx, tx, id, o) }
}

// Moments lists the latest recorded decisions, oldest first.
func (s *Store) Moments(ctx context.Context, id string) ([]migration.Moment, error) {
	rows, err := s.db.Query(ctx, `SELECT at, state, observation, decision FROM (SELECT * FROM decisions
		WHERE migration_id=$1 ORDER BY id DESC LIMIT $2) t ORDER BY id`, id, maxMoments)
	if err != nil {
		return nil, translate(err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[migration.Moment])
}
