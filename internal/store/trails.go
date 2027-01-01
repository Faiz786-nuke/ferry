package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"ferry/internal/trail"

	"github.com/jackc/pgx/v5"
)

// keptRequests is how many requests of each kind stay for one migration. The
// kinds are counted apart, so that slow requests can't push out failed ones.
const keptRequests = 2000

// SaveTrails keeps requests that a proxy sent.
func (s *Store) SaveTrails(ctx context.Context, id string, in trail.Message) error {
	rows := make([][]any, 0, len(in.Requests))
	late := time.Since(in.Sent) // also how wrong the proxy's clock is
	for _, r := range in.Requests {
		r.At = r.At.Add(late)
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		rows = append(rows, []any{id, r.ID, r.TraceID, r.Kept, r.At, b})
	}
	return s.tx(ctx, func(tx pgx.Tx) error {
		for _, r := range rows {
			if _, err := tx.Exec(ctx, `INSERT INTO kept_requests (migration_id, request_id, trace_id, kept, at, record) VALUES ($1,$2,$3,$4,$5,$6)`, r...); err != nil {
				return translate(err)
			}
		}
		return nil
	})
}

// Trails lists kept requests, newest first. Without kinds it lists all.
func (s *Store) Trails(ctx context.Context, id string, kinds []string, limit int) ([]trail.Record, error) {
	return s.trails(ctx, `SELECT record FROM kept_requests WHERE migration_id=$1 AND (cardinality($2::text[])=0 OR kept=ANY($2))
		ORDER BY at DESC, id DESC LIMIT $3`, id, append([]string{}, kinds...), limit)
}

// Trail finds requests by their own ID or by the ID of a trace.
func (s *Store) Trail(ctx context.Context, id, request string) ([]trail.Record, error) {
	return s.trails(ctx, `SELECT record FROM kept_requests WHERE migration_id=$1 AND (request_id=$2 OR (trace_id=$2 AND trace_id<>''))
		ORDER BY at DESC, id DESC LIMIT 20`, id, request)
}

func (s *Store) trails(ctx context.Context, q string, args ...any) ([]trail.Record, error) {
	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, translate(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[trail.Record])
	return out, translate(err)
}

// TrailCounts says how many requests are kept for each reason.
func (s *Store) TrailCounts(ctx context.Context, id string) (map[string]int, error) {
	rows, err := s.db.Query(ctx, `SELECT kept, count(*) FROM kept_requests WHERE migration_id=$1 GROUP BY kept`, id)
	if err != nil {
		return nil, translate(err)
	}
	out := map[string]int{}
	var kept string
	var n int
	_, err = pgx.ForEachRow(rows, []any{&kept, &n}, func() error { out[kept] = n; return nil })
	return out, translate(err)
}

func (s *Store) pruneTrails(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `DELETE FROM kept_requests WHERE at < now() - interval '7 days' OR id IN (
		SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY migration_id, kept ORDER BY at DESC, id DESC) AS n FROM kept_requests) t WHERE n > $1)`, keptRequests)
	return err
}

// EventAt returns the change that led to a version of a migration.
func (s *Store) EventAt(ctx context.Context, id string, version int64) (*Event, error) {
	rows, err := s.db.Query(ctx, `SELECT id, actor, action, detail, at, request_id FROM audit_events
		WHERE migration_id=$1 AND (detail->>'version'=$2 OR ($2='1' AND action='migration.created')) ORDER BY id LIMIT 1`, id, strconv.FormatInt(version, 10))
	if err != nil {
		return nil, translate(err)
	}
	e, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[Event])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return e, translate(err)
}

// EventsBy returns what one API request or worker step changed.
func (s *Store) EventsBy(ctx context.Context, id, request string) ([]Event, error) {
	rows, err := s.db.Query(ctx, `SELECT id, actor, action, detail, at, request_id FROM audit_events WHERE migration_id=$1 AND request_id=$2 AND request_id<>'' ORDER BY id LIMIT 50`, id, request)
	if err != nil {
		return nil, translate(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
	return out, translate(err)
}
