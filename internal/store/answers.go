package store

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"ferry/internal/migration"

	"github.com/jackc/pgx/v5"
)

// Comparison is how the answers of the two services compared on one route.
type Comparison struct {
	Route      string `json:"route"`
	Compared   int64  `json:"compared"`
	Mismatched int64  `json:"mismatched"`
	// Kinds counts the answers for each way in which they differed.
	Kinds map[string]int64 `json:"kinds,omitempty"`
}

// maxKinds limits what is kept for one route. An answer with random field
// names would otherwise fill the table.
const maxKinds = 50

// saveAnswers adds a proxy's comparisons, unless they are from before the
// current step. Every caller takes the rows in the same order, which prevents
// deadlocks.
func saveAnswers(ctx context.Context, tx pgx.Tx, id string, version int64, in []Comparison) error {
	if len(in) == 0 {
		return nil
	}
	in = slices.Clone(in)
	slices.SortFunc(in, func(a, b Comparison) int { return cmp.Compare(a.Route, b.Route) })
	b := &pgx.Batch{}
	for _, c := range in {
		b.Queue(`INSERT INTO answers AS a (migration_id, route, compared, mismatched)
			SELECT id, $3, $4, $5 FROM migrations WHERE id=$1 AND step_version <= $2
			ON CONFLICT (migration_id, route) DO UPDATE SET compared=a.compared+excluded.compared, mismatched=a.mismatched+excluded.mismatched`,
			id, version, c.Route, c.Compared, c.Mismatched)
		for _, k := range slices.Sorted(maps.Keys(c.Kinds)) {
			b.Queue(`INSERT INTO answer_differences AS d (migration_id, route, kind, answers)
				SELECT id, $3, $4, $5 FROM migrations WHERE id=$1 AND step_version <= $2
				AND (EXISTS (SELECT 1 FROM answer_differences WHERE migration_id=$1 AND route=$3 AND kind=$4)
					OR (SELECT count(*) FROM answer_differences WHERE migration_id=$1 AND route=$3) < $6)
				ON CONFLICT (migration_id, route, kind) DO UPDATE SET answers=d.answers+excluded.answers, last_at=now()`,
				id, version, c.Route, k, c.Kinds[k], maxKinds)
		}
	}
	return tx.SendBatch(ctx, b).Close()
}

// forgetAnswers starts again when a person restarts a step, usually after a fix.
func forgetAnswers(ctx context.Context, tx pgx.Tx, m migration.Migration) error {
	if !m.PhaseSince.IsZero() {
		return nil
	}
	_, err := tx.Exec(ctx, `WITH x AS (DELETE FROM answers WHERE migration_id=$1) DELETE FROM answer_differences WHERE migration_id=$1`, m.ID)
	return err
}

// Difference is one way in which answers differ.
type Difference struct {
	Kind    string    `json:"kind"`
	Answers int64     `json:"answers"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
}

// RouteAnswers are the compared answers of one route.
type RouteAnswers struct {
	Route       string       `json:"route"`
	Compared    int64        `json:"compared"`
	Mismatched  int64        `json:"mismatched"`
	Since       time.Time    `json:"since"`
	Differences []Difference `json:"differences"`
}

// Answers returns the routes with the most differences first.
func (s *Store) Answers(ctx context.Context, id string) (out []RouteAnswers, err error) {
	rows, err := s.db.Query(ctx, `SELECT a.route, a.compared, a.mismatched, a.since, d.kind, d.answers, d.first_at, d.last_at
		FROM answers a LEFT JOIN answer_differences d USING (migration_id, route) WHERE a.migration_id=$1
		ORDER BY a.mismatched DESC, a.route, d.answers DESC, d.kind`, id)
	if err != nil {
		return nil, translate(err)
	}
	defer rows.Close()
	for rows.Next() {
		var r RouteAnswers
		var kind *string
		var n *int64
		var first, last *time.Time
		if err := rows.Scan(&r.Route, &r.Compared, &r.Mismatched, &r.Since, &kind, &n, &first, &last); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Route != r.Route {
			r.Differences = []Difference{}
			out = append(out, r)
		}
		if kind != nil {
			o := &out[len(out)-1]
			o.Differences = append(o.Differences, Difference{*kind, *n, *first, *last})
		}
	}
	return out, rows.Err()
}
