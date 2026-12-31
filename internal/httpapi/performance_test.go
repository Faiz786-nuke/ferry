package httpapi

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"ferry/internal/auth"
	"ferry/internal/migration"
	"ferry/internal/perf"
	"ferry/internal/store"
)

func around(n int, typical, slow time.Duration) (r perf.Results) {
	rng := rand.New(rand.NewPCG(3, 4))
	for i := range n {
		d := typical
		if i%10 == 0 {
			d = slow
		}
		r.Add(i%100 != 0, time.Duration(float64(d)*math.Exp(.1*rng.NormFloat64())))
	}
	return r
}

func measuredRow(stage perf.Stage, route string, isNew bool, over time.Duration, r perf.Results) store.Measured {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return store.Measured{Row: perf.Row{Stage: stage, Route: route, New: isNew, Results: r}, Since: at, Until: at.Add(over)}
}

func testMigration(phase migration.Phase) migration.Migration {
	return migration.Migration{Name: "orders", Phase: phase, Spec: migration.Spec{
		Routes: []migration.Route{{Method: "POST", Path: "/b"}, {Method: "GET", Path: "/a"}}}.WithDefaults()}
}

func TestPerformanceHeadline(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		name          string
		before, after perf.Results
		want, tone    string
	}{
		{"nothing", perf.Results{}, perf.Results{}, "Nothing measured yet", "idle"},
		{"old only", around(1000, 10*ms, 40*ms), perf.Results{}, "The old service is being measured", "idle"},
		{"too few", around(1000, 10*ms, 40*ms), around(15, ms, ms), "Not enough requests", "idle"},
		{"few", around(1000, 10*ms, 10*ms), around(100, 5*ms, 5*ms), "The new service is 50% faster", "good"},
		{"faster", around(1000, 10*ms, 40*ms), around(1000, 5*ms, 10*ms), "The new service is 75% faster", "good"},
		{"slower", around(1000, 10*ms, 40*ms), around(1000, 10*ms, 80*ms), "The new service is 100% slower", "warn"},
		{"same", around(1000, 10*ms, 40*ms), around(1000, 10*ms, 40*ms), "about as fast", "same"},
		{"typical faster", around(1000, 10*ms, 40*ms), around(1000, 5*ms, 40*ms), "Typical requests are 50% faster, slow ones take as long", "good"},
		{"typical slower", around(1000, 10*ms, 40*ms), around(1000, 20*ms, 40*ms), "Typical requests are 100% slower, slow ones take as long", "warn"},
		{"mixed", around(1000, 10*ms, 40*ms), around(1000, 5*ms, 80*ms), "Typical requests are 50% faster, but slow ones got 100% slower", "warn"},
		{"mixed the other way", around(1000, 10*ms, 40*ms), around(1000, 20*ms, 20*ms), "Typical requests are 100% slower, but slow ones got", "warn"},
	} {
		var in []store.Measured
		if c.before.Requests > 0 {
			in = append(in, measuredRow(perf.Before, "GET /a", false, time.Minute, c.before))
		}
		if c.after.Requests > 0 {
			in = append(in, measuredRow(perf.After, "GET /a", true, time.Minute, c.after))
		}
		got, detail, tone := newPerformance(testMigration(migration.Observing), in, nil, nil).Headline()
		// Buckets are up to 5% off, so a few percent more or less are fine.
		near := false
		for _, d := range []int{0, -1, 1, -2, 2, -3, 3, -4, 4} {
			near = near || strings.Contains(upper(got), shift(c.want, d))
		}
		if !near || tone != c.tone || detail == "" {
			t.Errorf("%s: %q (%s), %s", c.name, got, tone, detail)
		}
	}
}

// shift changes the first percentage in a text a little.
func shift(s string, d int) string {
	i := strings.IndexByte(s, '%')
	if i < 0 {
		return s
	}
	j := i
	for j > 0 && s[j-1] >= '0' && s[j-1] <= '9' {
		j--
	}
	var n int
	_, _ = fmt.Sscan(s[j:i], &n)
	return fmt.Sprint(s[:j], n+d, s[i:])
}

func TestPerformanceReport(t *testing.T) {
	const ms = time.Millisecond
	m := testMigration(migration.CanaryPhase)
	before := []store.Measured{
		measuredRow(perf.Before, "GET /a", false, 100*time.Second, around(1000, 10*ms, 40*ms)),
		measuredRow(perf.Before, "POST /b", false, 100*time.Second, around(1000, 10*ms, 20*ms)),
	}
	during := measuredRow(perf.During, "GET /a", true, time.Second, around(500, 4*ms, 8*ms))
	p := newPerformance(m, append(before, during), nil, nil)
	if p.Stage != perf.During || p.Before.Requests != 2000 || p.Before.PerSecond != 20 || p.After.PerSecond != 0 || !strings.Contains(strings.Join(p.Notes, " "), "only part of the traffic") {
		t.Errorf("while moving: %+v", p)
	}
	if text, _, _ := p.Headline(); !strings.HasPrefix(text, "So far: ") {
		t.Error(text)
	}

	m.Phase, m.OnNewData = migration.Observing, true
	after := []store.Measured{
		measuredRow(perf.After, "GET /a", true, 100*time.Second, around(3000, 4*ms, 8*ms)),
		measuredRow(perf.After, "POST /b", true, 100*time.Second, around(200, 10*ms, 90*ms)),
	}
	steps := []store.CutoverStep{{HoldID: "failed", TookMS: 900}, {HoldID: "x", OK: true, TookMS: 30}, {HoldID: "x", OK: true, TookMS: 12}}
	p = newPerformance(m, append(append(before, during), after...), nil, steps)
	if p.Stage != perf.After || p.After.Requests != 3200 || p.SwitchMS != 42 {
		t.Errorf("after the move: %+v", p)
	}
	if len(p.Routes) != 2 || p.Routes[0].Route != "POST /b" || p.Routes[0].Change != perf.Slower || p.Routes[1].Change != perf.Faster {
		t.Errorf("routes: %+v", p.Routes)
	}
	notes := strings.Join(p.Notes, " ")
	if !strings.Contains(notes, "60% more requests per second") || !strings.Contains(notes, "1 of 2 routes got slower") {
		t.Error(notes)
	}

	rare := around(3000, 4*ms, 8*ms)
	for range 60 {
		rare.Add(true, 500*ms)
	}
	q := newPerformance(m, append(before[:1:1], measuredRow(perf.After, "GET /a", true, 100*time.Second, rare)), nil, nil)
	if !strings.Contains(strings.Join(q.Notes, " "), "slowest 1% of requests got slower") {
		t.Error("a slower tail isn't mentioned", q.Notes)
	}

	// It survives the way through the API, because the command writes it too.
	b, _ := json.Marshal(p)
	var back Performance
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if a, b := p.Markdown(), back.Markdown(); a != b || !strings.Contains(a, "| `POST /b` |") || !strings.Contains(a, "took 42 ms") {
		t.Errorf("%s\n%s", a, b)
	}

	v := newPerformanceView(m, p)
	for _, r := range append(v.Figures[:4:4], v.Routes[0].figure) {
		if r.BeforeW < 0 || r.BeforeW > 100 || r.AfterW < 0 || r.AfterW > 100 {
			t.Errorf("%+v", r)
		}
	}
	if !v.Spread || len(v.Times) < 3 || v.Over {
		t.Errorf("spread %v with %d times, over time %v", v.Spread, len(v.Times), v.Over)
	}
	for i, x := range v.Times {
		if x.At <= 0 || x.At >= 100 || (i > 0 && x.At-v.Times[i-1].At < 9) {
			t.Errorf("labels overlap: %+v", v.Times)
		}
	}
}

func TestPerformanceTimeline(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f := func(ms int) perf.Figures { return perf.Figures{P95: time.Duration(ms) * time.Millisecond} }
	var v performanceView
	v.timeline([]TimelinePoint{{at, perf.Before, f(30), f(0)}, {at.Add(time.Minute), perf.During, f(0), f(0)}, {at.Add(2 * time.Minute), perf.During, f(30), f(10)}, {at.Add(4 * time.Minute), perf.After, f(0), f(12)}})
	if !v.Over || v.Levels[0].Text != "40 ms" || v.OldLine != "M0 25.0L500 25.0" || v.NewLine != "M500 75.0L1000 70.0" || len(v.Bands) != 3 || len(v.Hits) != 3 {
		t.Errorf("%+v", v)
	}
	sum := 0.0
	for _, b := range v.Bands {
		sum += b.Width
	}
	if sum != 100 {
		t.Errorf("the stages fill %g%%", sum)
	}
}

func TestPerformanceAPI(t *testing.T) {
	e := setup(t, nil)
	m := e.migration()
	proxy, viewer := e.token(auth.Proxy, "o@example.com"), e.token(auth.Viewer, "v@example.com")
	none := store.SideCounts{Hist: make([]int64, len(store.Buckets)+1)}
	if err := e.st.SaveReport(ctx, m.ID, store.Report{ProxyID: "p", Seq: 1, Legacy: none, Candidate: none}); err != nil {
		t.Fatal(err)
	}
	send := func(edit func(*perf.Message)) (int, string) {
		in := perf.Message{ProxyID: "p", Seq: time.Now().UnixNano(), Seconds: 5, Rows: []perf.Row{{Stage: perf.Before, Route: "GET /", Results: around(300, time.Millisecond, 2*time.Millisecond)}}}
		if edit != nil {
			edit(&in)
		}
		b, _ := json.Marshal(in)
		return e.req("POST", "/v1/projects/"+e.project.ID+"/proxy/performance?migration="+m.ID, proxy, string(b))
	}
	if code, body := send(nil); code != 204 {
		t.Fatal(code, body)
	}
	for name, edit := range map[string]func(*perf.Message){
		"unknown route":     func(m *perf.Message) { m.Rows[0].Route = "GET /secret" },
		"unknown stage":     func(m *perf.Message) { m.Rows[0].Stage = "later" },
		"the same twice":    func(m *perf.Message) { m.Rows = append(m.Rows, m.Rows[0]) },
		"wrong sum":         func(m *perf.Message) { m.Rows[0].Requests++ },
		"more errors":       func(m *perf.Message) { m.Rows[0].Errors = 1e6 },
		"negative":          func(m *perf.Message) { m.Rows[0].TotalUS = -1 },
		"no sequence":       func(m *perf.Message) { m.Seq = 0 },
		"from the future":   func(m *perf.Message) { m.Ago = -9 },
		"a strange proxy":   func(m *perf.Message) { m.ProxyID = "../x" },
		"too many counters": func(m *perf.Message) { m.Rows[0].Hist = make([]int64, 5000) },
	} {
		if code, body := send(edit); code != 400 {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	code, body := e.req("GET", "/v1/projects/"+e.project.ID+"/migrations/"+m.ID+"/performance", viewer, "")
	var p Performance
	if err := json.Unmarshal([]byte(body), &p); code != 200 || err != nil || p.Before.Requests != 300 || p.Before.P95 == 0 || p.After.Requests != 0 || len(p.Timeline) != 1 {
		t.Fatalf("%d %v %s", code, err, body)
	}
}
