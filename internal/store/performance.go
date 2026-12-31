package store

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"time"

	"ferry/internal/migration"
	"ferry/internal/perf"

	"github.com/jackc/pgx/v5"
)

// slotFor makes slots longer the longer a step lasts.
func slotFor(age time.Duration) time.Duration {
	switch {
	case age < 10*time.Minute:
		return 5 * time.Second
	case age < 2*time.Hour:
		return time.Minute
	case age < 24*time.Hour:
		return 10 * time.Minute
	}
	return time.Hour
}

const mergeResults = `requests=p.requests+excluded.requests, errors=p.errors+excluded.errors, total_us=p.total_us+excluded.total_us,
	max_us=greatest(p.max_us, excluded.max_us), hist=add_hist(p.hist, excluded.hist)`

// SavePerformance adds a proxy's measurements. A message that arrives twice, or
// after its proxy was forgotten, changes nothing.
func (s *Store) SavePerformance(ctx context.Context, m migration.Migration, in perf.Message) error {
	rows := slices.Clone(in.Rows)
	slices.SortFunc(rows, func(a, b perf.Row) int { // one order for everyone prevents deadlocks
		c := cmp.Or(cmp.Compare(a.Stage, b.Stage), cmp.Compare(a.Route, b.Route))
		if c == 0 && a.New != b.New {
			c = 1
			if b.New {
				c = -1
			}
		}
		return c
	})
	type side struct {
		stage perf.Stage
		isNew bool
	}
	var order []side
	sums := map[side]*perf.Results{}
	for _, r := range rows {
		k := side{r.Stage, r.New}
		if sums[k] == nil {
			sums[k], order = &perf.Results{}, append(order, k)
		}
		sums[k].Merge(r.Results)
	}
	slices.SortFunc(order, func(a, b side) int {
		c := cmp.Compare(a.stage, b.stage)
		if c == 0 && a.isNew {
			c = 1
		} else if c == 0 {
			c = -1
		}
		return c
	})
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE proxies SET performance_seq=$3 WHERE migration_id=$1 AND id=$2 AND performance_seq < $3`, m.ID, in.ProxyID, in.Seq)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		b := &pgx.Batch{}
		ago, long := time.Duration(in.Ago*float64(time.Second)), time.Duration(in.Seconds*float64(time.Second))
		for _, r := range rows {
			b.Queue(`INSERT INTO performance AS p (migration_id, stage, route, is_new, requests, errors, total_us, max_us, hist, since, until)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, now() - $10::interval - $11::interval, now() - $10::interval)
				ON CONFLICT (migration_id, stage, route, is_new) DO UPDATE SET `+mergeResults+`,
				since=least(p.since, excluded.since), until=greatest(p.until, excluded.until)`,
				m.ID, r.Stage, r.Route, r.New, r.Requests, r.Errors, r.TotalUS, r.MaxUS, r.Hist, ago, long)
		}
		width := slotFor(time.Since(m.PhaseSince)).Seconds()
		for _, k := range order {
			r := sums[k]
			b.Queue(`INSERT INTO performance_slots AS p (migration_id, at, stage, is_new, requests, errors, total_us, max_us, hist)
				VALUES ($1, to_timestamp(floor(extract(epoch FROM now() - $2::interval - $3::interval / 2) / $4) * $4), $5,$6,$7,$8,$9,$10,$11)
				ON CONFLICT (migration_id, at, stage, is_new) DO UPDATE SET `+mergeResults,
				m.ID, ago, long, width, k.stage, k.isNew, r.Requests, r.Errors, r.TotalUS, r.MaxUS, r.Hist)
		}
		return tx.SendBatch(ctx, b).Close()
	})
}

// forgetPerformance drops measurements that a change makes meaningless.
func forgetPerformance(ctx context.Context, tx pgx.Tx, before, after migration.Migration) (err error) {
	switch {
	case before.Phase == migration.Draft && !reflect.DeepEqual(before.Spec, after.Spec): // other services or routes
		_, err = tx.Exec(ctx, `WITH x AS (DELETE FROM performance WHERE migration_id=$1) DELETE FROM performance_slots WHERE migration_id=$1`, after.ID)
	case after.Phase == migration.CanaryPhase && after.PhaseSince.IsZero(): // the step starts again, usually with a corrected service
		_, err = tx.Exec(ctx, `DELETE FROM performance WHERE migration_id=$1 AND stage='during' AND is_new`, after.ID)
	}
	return err
}

// Measured are the results of one route on one service in one stage.
type Measured struct {
	perf.Row
	Since, Until time.Time
}

// Performance returns everything measured by route.
func (s *Store) Performance(ctx context.Context, id string) (out []Measured, err error) {
	rows, err := s.db.Query(ctx, `SELECT stage, route, is_new, requests, errors, total_us, max_us, hist, since, until
		FROM performance WHERE migration_id=$1 ORDER BY route, stage, is_new`, id)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()
	for rows.Next() {
		var m Measured
		if err := rows.Scan(&m.Stage, &m.Route, &m.New, &m.Requests, &m.Errors, &m.TotalUS, &m.MaxUS, &m.Hist, &m.Since, &m.Until); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// PerformancePoint is a stretch of time with the results of both services.
type PerformancePoint struct {
	At       time.Time
	Stage    perf.Stage
	Old, New perf.Results
}

// PerformanceOverTime returns at most about n points, oldest first. Points of
// different stages are never joined.
func (s *Store) PerformanceOverTime(ctx context.Context, id string, n int) (out []PerformancePoint, err error) {
	rows, err := s.db.Query(ctx, `WITH x AS (SELECT min(at) AS start, greatest(extract(epoch FROM max(at) - min(at)) / $2, 5) AS width
			FROM performance_slots WHERE migration_id=$1)
		SELECT at, floor(extract(epoch FROM at - start) / width)::bigint, stage, is_new, requests, errors, total_us, max_us, hist
		FROM performance_slots, x WHERE migration_id=$1 ORDER BY at, array_position(ARRAY['before','during','after'], stage)`, id, n)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()
	last := int64(-1)
	for rows.Next() {
		var at time.Time
		var part int64
		var stage perf.Stage
		var isNew bool
		var r perf.Results
		if err := rows.Scan(&at, &part, &stage, &isNew, &r.Requests, &r.Errors, &r.TotalUS, &r.MaxUS, &r.Hist); err != nil {
			return nil, err
		}
		if part != last || out[len(out)-1].Stage != stage {
			out, last = append(out, PerformancePoint{At: at, Stage: stage}), part
		}
		p := &out[len(out)-1]
		if isNew {
			p.New.Merge(r)
		} else {
			p.Old.Merge(r)
		}
	}
	return out, rows.Err()
}
