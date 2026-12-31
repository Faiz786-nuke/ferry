package pgmove

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const chunkRows = 5000

// Result is the outcome of comparing every row.
type Result struct {
	Rows        int64
	Differences int64
	// Examples name a few rows by primary key. They never include other values.
	Examples []string
}

// CompareOptions adjusts a comparison.
type CompareOptions struct {
	Schemas []string
	// IgnoreColumns are written as "table.column" or "*.column".
	IgnoreColumns []string
	// settle decides whether rows that looked different really are. It is nil
	// when neither database is changing.
	settle func(ctx context.Context, t rowSet, keys [][]string) ([]string, error)
}

// Verify compares every row while both databases are in use.
func (m *Mover) Verify(ctx context.Context) (Result, error) {
	return Compare(ctx, m.db[Source], m.db[Target], CompareOptions{Schemas: m.opt.Schemas, settle: m.settle})
}

// Compare compares every row of two databases.
func Compare(ctx context.Context, a, b *pgxpool.Pool, o CompareOptions) (res Result, err error) {
	ts, err := tables(ctx, a, o.Schemas)
	if err != nil {
		return res, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, t := range ts {
		if t.partitioned {
			continue
		}
		if len(t.keys) == 0 {
			return res, fmt.Errorf("table %s has no primary key", t)
		}
		t.cols = slices.DeleteFunc(slices.Clone(t.cols), func(c string) bool {
			return slices.Contains(o.IgnoreColumns, t.name+"."+c) || slices.Contains(o.IgnoreColumns, "*."+c)
		})
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			r, e := compareTable(ctx, rowSet{table: t, a: a, b: b}, o)
			mu.Lock()
			defer mu.Unlock()
			res.Rows += r.Rows
			res.Differences += r.Differences
			res.Examples = append(res.Examples, r.Examples...)
			if e != nil && err == nil {
				err = fmt.Errorf("table %s: %w", t, e)
				cancel()
			}
		})
	}
	wg.Wait()
	slices.Sort(res.Examples)
	res.Examples = res.Examples[:min(len(res.Examples), 10)]
	return res, err
}

// rowSet is one table in both databases.
type rowSet struct {
	table
	a, b *pgxpool.Pool
}

func (t rowSet) keyList(suffix string) string {
	out := make([]string, len(t.keys))
	for i, k := range t.keys {
		out[i] = q(k) + suffix
	}
	return strings.Join(out, ", ")
}

// params writes ($1::bigint, $2::text) starting at a parameter number.
func (t rowSet) params(from int) string {
	out := make([]string, len(t.keys))
	for i := range t.keys {
		out[i] = fmt.Sprintf("$%d::text::%s", from+i, t.types[i])
	}
	return "ROW(" + strings.Join(out, ", ") + ")"
}

func (t rowSet) hash() string {
	cols := make([]string, len(t.cols))
	for i, c := range t.cols {
		cols[i] = q(c)
	}
	return `hashtextextended(ROW(` + strings.Join(cols, ", ") + `)::text COLLATE "C", 0)`
}

func (t rowSet) where(lo, hi []string) (string, []any) {
	var cond []string
	var args []any
	add := func(op string, k []string) {
		if k != nil {
			cond = append(cond, "ROW("+t.keyList("")+") "+op+" "+t.params(len(args)+1))
			for _, v := range k {
				args = append(args, v)
			}
		}
	}
	add(">", lo)
	add("<=", hi)
	if cond == nil {
		return "", nil
	}
	return " WHERE " + strings.Join(cond, " AND "), args
}

func compareTable(ctx context.Context, t rowSet, o CompareOptions) (res Result, err error) {
	var lo []string
	for {
		// Read a chunk of the old table and note where it ends.
		where, args := t.where(lo, nil)
		var n int64
		var sum string
		var hi []string
		if err = t.a.QueryRow(ctx, fmt.Sprintf(`WITH c AS MATERIALIZED (SELECT %s, %s AS ferry_hash FROM %s%s ORDER BY %s LIMIT %d)
			SELECT count(*), coalesce(sum(ferry_hash::numeric), 0)::text, (SELECT ARRAY[%s] FROM c ORDER BY %s LIMIT 1) FROM c`,
			t.keyList(""), t.hash(), t.ident(), where, t.keyList(""), chunkRows, t.keyList("::text"), t.keyList(" DESC")), args...).Scan(&n, &sum, &hi); err != nil {
			return res, err
		}
		last := n < chunkRows
		if last {
			hi = nil // also catches extra rows after the end
		}
		where, args = t.where(lo, hi)
		var n2 int64
		var sum2 string
		if err = t.b.QueryRow(ctx, fmt.Sprintf(`SELECT count(*), coalesce(sum(%s::numeric), 0)::text FROM %s%s`, t.hash(), t.ident(), where), args...).Scan(&n2, &sum2); err != nil {
			return res, err
		}
		res.Rows += n
		if n != n2 || sum != sum2 {
			keys, err := t.suspects(ctx, lo, hi)
			if err != nil {
				return res, err
			}
			var found []string
			if o.settle != nil && len(keys) > 0 {
				found, err = o.settle(ctx, t, keys)
			} else {
				found, err = t.differences(ctx, keys)
			}
			if err != nil {
				return res, err
			}
			res.Differences += int64(len(found))
			res.Examples = append(res.Examples, found[:min(len(found), 10)]...)
		}
		if last {
			return res, nil
		}
		lo = hi
	}
}

func (t rowSet) hashes(ctx context.Context, db *pgxpool.Pool, where string, args []any) (map[string]int64, map[string][]string, error) {
	rows, err := db.Query(ctx, fmt.Sprintf("SELECT ARRAY[%s], %s FROM %s%s", t.keyList("::text"), t.hash(), t.ident(), where), args...)
	if err != nil {
		return nil, nil, err
	}
	hs, ks := map[string]int64{}, map[string][]string{}
	var k []string
	var h int64
	_, err = pgx.ForEachRow(rows, []any{&k, &h}, func() error {
		id := strings.Join(k, "\x00")
		hs[id], ks[id] = h, slices.Clone(k)
		return nil
	})
	return hs, ks, err
}

// suspects lists the keys in a range whose rows look different.
func (t rowSet) suspects(ctx context.Context, lo, hi []string) ([][]string, error) {
	where, args := t.where(lo, hi)
	ha, ka, err := t.hashes(ctx, t.a, where, args)
	if err != nil {
		return nil, err
	}
	hb, kb, err := t.hashes(ctx, t.b, where, args)
	if err != nil {
		return nil, err
	}
	var out [][]string
	for id, k := range ka {
		if h, ok := hb[id]; !ok || h != ha[id] {
			out = append(out, k)
		}
	}
	for id, k := range kb {
		if _, ok := ha[id]; !ok {
			out = append(out, k)
		}
	}
	return out, nil
}

func (t rowSet) byKeys(ctx context.Context, db *pgxpool.Pool, keys [][]string) (map[string]int64, error) {
	cols := make([][]string, len(t.keys))
	for _, k := range keys {
		for i, v := range k {
			cols[i] = append(cols[i], v)
		}
	}
	arrays, casts, args := make([]string, len(cols)), make([]string, len(cols)), make([]any, len(cols))
	for i := range cols {
		arrays[i] = fmt.Sprintf("$%d::text[]", i+1)
		casts[i] = fmt.Sprintf("k%d::%s", i, t.types[i])
		args[i] = cols[i]
	}
	names := make([]string, len(cols))
	for i := range cols {
		names[i] = fmt.Sprintf("k%d", i)
	}
	h, _, err := t.hashes(ctx, db, fmt.Sprintf(" WHERE ROW(%s) IN (SELECT %s FROM unnest(%s) AS ferry_keys(%s))",
		t.keyList(""), strings.Join(casts, ", "), strings.Join(arrays, ", "), strings.Join(names, ", ")), args)
	return h, err
}

func (t rowSet) differences(ctx context.Context, keys [][]string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	a, err := t.byKeys(ctx, t.a, keys)
	if err != nil {
		return nil, err
	}
	b, err := t.byKeys(ctx, t.b, keys)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, k := range keys {
		if d := t.describe(k, a, b); d != "" {
			out = append(out, d)
		}
	}
	return out, nil
}

func (t rowSet) describe(k []string, a, b map[string]int64) string {
	id := strings.Join(k, "\x00")
	ha, inA := a[id]
	hb, inB := b[id]
	where := fmt.Sprintf("%s (%s = %s)", t.table, strings.Join(t.keys, ", "), strings.Join(k, ", "))
	switch {
	case inA && !inB:
		return where + " is missing from the new database"
	case !inA && inB:
		return where + " exists only in the new database"
	case ha != hb:
		return where + " has different values"
	}
	return ""
}

// settle separates real differences from changes that are still on their way.
// It reads the old rows, waits until the new database has caught up to that
// moment, reads the new rows, and reads the old rows again. If an old row didn't
// change in between, the answer for that row is certain.
func (m *Mover) settle(ctx context.Context, t rowSet, keys [][]string) (found []string, err error) {
	for try := 0; len(keys) > 0; try++ {
		if try > 50 {
			return nil, fmt.Errorf("%d rows change too often to compare", len(keys))
		}
		before, err := t.byKeys(ctx, t.a, keys)
		if err != nil {
			return nil, err
		}
		id := fmt.Sprintf("verify-%d-%s", time.Now().UnixNano(), t.table)
		if err := m.Marker(ctx, Source, id); err != nil {
			return nil, err
		}
		wctx, cancel := context.WithTimeout(ctx, time.Minute)
		err = m.WaitMarker(wctx, Target, id)
		cancel()
		if err != nil {
			return nil, err
		}
		b, err := t.byKeys(ctx, t.b, keys)
		if err != nil {
			return nil, err
		}
		after, err := t.byKeys(ctx, t.a, keys)
		if err != nil {
			return nil, err
		}
		var again [][]string
		for _, k := range keys {
			id := strings.Join(k, "\x00")
			h1, ok1 := before[id]
			h2, ok2 := after[id]
			if ok1 != ok2 || h1 != h2 {
				again = append(again, k)
			} else if d := t.describe(k, before, b); d != "" {
				found = append(found, d)
			}
		}
		keys = again
	}
	return found, nil
}
