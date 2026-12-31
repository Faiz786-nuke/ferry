package store

import (
	"testing"
	"time"

	"ferry/internal/migration"
	"ferry/internal/perf"
)

func measurements(seq int64, rows ...perf.Row) perf.Message {
	return perf.Message{ProxyID: "p", Seq: seq, Seconds: 5, Rows: rows}
}

func row(stage perf.Stage, route string, isNew bool, n int, took time.Duration) perf.Row {
	r := perf.Row{Stage: stage, Route: route, New: isNew}
	for range n {
		r.Add(true, took)
	}
	return r
}

func TestPerformance(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	save := func(in perf.Message) {
		t.Helper()
		if err := s.SavePerformance(ctx, m, in); err != nil {
			t.Fatal(err)
		}
	}
	// total returns the requests per stage and side, by route or over time.
	total := func(slots bool) map[string]int64 {
		t.Helper()
		out := map[string]int64{}
		add := func(stage perf.Stage, isNew bool, r perf.Results) {
			if r.Requests == 0 {
				return
			}
			if !r.Valid() {
				t.Errorf("%s: %+v doesn't add up", stage, r)
			}
			k := string(stage)
			if isNew {
				k += " new"
			}
			out[k] += r.Requests
		}
		if slots {
			ps, err := s.PerformanceOverTime(ctx, m.ID, 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range ps {
				add(p.Stage, false, p.Old)
				add(p.Stage, true, p.New)
			}
			return out
		}
		rs, err := s.Performance(ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			if r.Until.Before(r.Since) {
				t.Errorf("%+v", r)
			}
			add(r.Stage, r.New, r.Results)
		}
		return out
	}
	expect := func(what string, want map[string]int64) {
		t.Helper()
		for _, slots := range []bool{false, true} {
			got := total(slots)
			for _, k := range []string{"before", "during", "during new", "after new"} {
				if got[k] != want[k] {
					t.Errorf("%s, over time %v: %q is %d, want %d", what, slots, k, got[k], want[k])
				}
			}
		}
	}

	save(measurements(1, row(perf.Before, "GET /a", false, 9, time.Millisecond)))
	expect("from an unknown proxy", nil)
	if err := s.SaveReport(ctx, m.ID, Report{ProxyID: "p", Seq: 1, Legacy: SideCounts{Hist: hist(0, 0)}, Candidate: SideCounts{Hist: hist(0, 0)}}); err != nil {
		t.Fatal(err)
	}
	first := measurements(1, row(perf.Before, "GET /a", false, 10, time.Millisecond), row(perf.Before, "", false, 5, 80*time.Millisecond))
	save(first)
	save(first) // the answer was lost, so the proxy sends it again
	save(measurements(2, row(perf.Before, "GET /a", false, 10, 40*time.Millisecond)))
	expect("one stage", map[string]int64{"before": 25})
	rs, _ := s.Performance(ctx, m.ID)
	if len(rs) != 2 || rs[1].Route != "GET /a" || rs[1].MaxUS != 40_000 || rs[1].TotalUS != 410_000 {
		t.Errorf("%+v", rs)
	}

	save(measurements(3, row(perf.During, "GET /a", false, 7, time.Millisecond), row(perf.During, "GET /a", true, 3, time.Millisecond), row(perf.After, "GET /a", true, 2, time.Millisecond)))
	expect("all stages", map[string]int64{"before": 25, "during": 7, "during new": 3, "after new": 2})

	mutate := func(f func(*migration.Migration)) {
		t.Helper()
		var err error
		if m, err = s.Mutate(ctx, Change{ID: m.ID, Actor: "a", Action: "x", Apply: func(m *migration.Migration) error { f(m); return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	// A new configuration in draft can name other services.
	mutate(func(m *migration.Migration) { m.Spec.MinProxies = 3 })
	expect("after a change of the configuration", nil)
	save(measurements(4, row(perf.Before, "GET /a", false, 10, time.Millisecond), row(perf.During, "GET /a", true, 3, time.Millisecond)))
	mutate(func(m *migration.Migration) { m.Phase = migration.ShadowPhase })
	mutate(func(m *migration.Migration) { m.Phase = migration.CanaryPhase })
	mutate(func(m *migration.Migration) { m.PhaseSince = time.Time{} }) // the step starts again
	if got := total(false); got["before"] != 10 || got["during new"] != 0 {
		t.Errorf("after a restart of the step: %v", got)
	}

	// Long after the end, only the totals stay.
	mutate(func(m *migration.Migration) { m.Phase = migration.Observing })
	mutate(func(m *migration.Migration) { m.Phase = migration.Finalised })
	if _, err := s.db.Exec(ctx, `UPDATE migrations SET updated_at=now()-interval '91 days'`); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneSamples(ctx); err != nil {
		t.Fatal(err)
	}
	if a, b := total(false), total(true); a["before"] != 10 || len(b) != 0 {
		t.Errorf("after 90 days: %v and %v", a, b)
	}
}

func TestPerformancePointsAreFew(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	if err := s.SaveReport(ctx, m.ID, Report{ProxyID: "p", Seq: 1, Legacy: SideCounts{Hist: hist(0, 0)}, Candidate: SideCounts{Hist: hist(0, 0)}}); err != nil {
		t.Fatal(err)
	}
	for i := range 60 {
		in := measurements(int64(i+1), row(perf.Before, "GET /a", false, 10, time.Millisecond))
		if in.Ago = float64(300 - 5*i); i >= 30 {
			in.Rows[0].Stage = perf.During
		}
		if err := s.SavePerformance(ctx, m, in); err != nil {
			t.Fatal(err)
		}
	}
	ps, err := s.PerformanceOverTime(ctx, m.ID, 10)
	if err != nil || len(ps) < 9 || len(ps) > 13 {
		t.Fatalf("%d points, %v", len(ps), err)
	}
	var sum int64
	for i, p := range ps {
		sum += p.Old.Requests
		if i > 0 && (!p.At.After(ps[i-1].At) || p.Stage == perf.Before && ps[i-1].Stage == perf.During) {
			t.Errorf("point %d is out of order", i)
		}
	}
	if sum != 600 {
		t.Errorf("%d requests", sum)
	}
}
