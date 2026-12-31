package store

import (
	"fmt"
	"testing"
	"time"

	"ferry/internal/migration"
)

func TestAnswers(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	h := make([]int64, len(Buckets)+1)
	seq := int64(0)
	report := func(version int64, in ...Comparison) Report {
		seq++
		return Report{ProxyID: "p", Seq: seq, ConfigVersion: version, Legacy: SideCounts{Hist: h}, Candidate: SideCounts{Hist: h}, Answers: in}
	}
	save := func(r Report) {
		t.Helper()
		if err := s.SaveReport(ctx, m.ID, r); err != nil {
			t.Fatal(err)
		}
	}
	read := func() []RouteAnswers {
		t.Helper()
		as, err := s.Answers(ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		return as
	}
	r := report(m.Version, Comparison{Route: "GET /b", Compared: 10}, Comparison{Route: "GET /a", Compared: 5, Mismatched: 2, Kinds: map[string]int64{"x differs": 2, "y is new": 1}})
	save(r)
	save(r) // delivered twice
	save(report(m.Version, Comparison{Route: "GET /a", Compared: 5, Mismatched: 1, Kinds: map[string]int64{"y is new": 1}}))
	save(report(m.StepVersion-1, Comparison{Route: "GET /a", Compared: 99, Mismatched: 99, Kinds: map[string]int64{"old": 99}}))
	as := read()
	if len(as) != 2 || as[0].Route != "GET /a" || as[0].Compared != 10 || as[0].Mismatched != 3 || as[1].Compared != 10 || len(as[1].Differences) != 0 ||
		len(as[0].Differences) != 2 || as[0].Differences[0].Answers != 2 || as[0].Differences[1].Answers != 2 {
		t.Fatalf("%+v", as)
	}
	many := map[string]int64{}
	for i := range 2 * maxKinds {
		many[fmt.Sprintf("k%d differs", i)] = 1
	}
	save(report(m.Version, Comparison{Route: "GET /a", Compared: 1, Mismatched: 1, Kinds: many}))
	if n := len(read()[0].Differences); n != maxKinds {
		t.Fatal(n, "kinds were kept")
	}
	// The next step keeps them, a restarted one doesn't.
	change := func(f func(*migration.Migration)) {
		t.Helper()
		var err error
		if m, err = s.Mutate(ctx, Change{ID: m.ID, Actor: "a", Action: "a", Apply: func(m *migration.Migration) error { f(m); return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	change(func(m *migration.Migration) { m.Phase = migration.ShadowPhase })
	if len(read()) != 2 {
		t.Fatal("lost on the way to the next step")
	}
	change(func(m *migration.Migration) { m.PhaseSince = time.Time{} })
	if as := read(); len(as) != 0 {
		t.Fatalf("%+v", as)
	}
}

func TestActivity(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	other, err := s.CreateProject(ctx, "other", "o@example.com", "setup")
	if err != nil {
		t.Fatal(err)
	}
	all, err := s.Activity(ctx, []string{m.ProjectID}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) < 2 || all[0].Migration == nil || *all[0].Migration != m.Name || *all[0].MigrationID != m.ID || all[len(all)-1].Migration != nil {
		t.Fatalf("%+v", all)
	}
	for _, a := range all {
		if a.ProjectID == other.ID {
			t.Fatal("shows another project")
		}
	}
	older, err := s.Activity(ctx, []string{m.ProjectID}, all[0].ID, 50)
	if err != nil || len(older) != len(all)-1 {
		t.Fatal(len(older), err)
	}
	both, err := s.Activity(ctx, []string{m.ProjectID, other.ID}, 0, 50)
	if err != nil || len(both) != len(all)+1 {
		t.Fatal(len(both), err)
	}
}
