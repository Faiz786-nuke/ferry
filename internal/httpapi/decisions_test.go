package httpapi

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"ferry/internal/auth"
	"ferry/internal/migration"
)

func testDecisions() (migration.Migration, []migration.Moment) {
	spec := migration.Spec{Legacy: migration.Upstream{URL: "http://a:1"}, Candidate: migration.Upstream{URL: "http://b:1"},
		Routes: []migration.Route{{Method: "GET", Path: "/x", ReadOnly: true}}}.WithDefaults()
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	m := migration.Migration{Name: "x", Spec: spec, Phase: migration.CanaryPhase, PhaseSince: start}
	var ms []migration.Moment
	for i, failed := range []int64{0, 0, 9} {
		at := start.Add(time.Duration(i) * time.Second)
		o := migration.Observation{Proxies: 1, StepLegacy: migration.Count{Requests: 1e5, Errors: 100}, Recent: []migration.Slot{{New: migration.Count{Requests: 200, Errors: failed}}}}
		ms = append(ms, migration.Moment{At: at, State: m.State(), Observation: o, Decision: migration.Decide(m, o, at)})
	}
	return m, ms
}

func TestDecisionsView(t *testing.T) {
	m, ms := testDecisions()
	last := ms[len(ms)-1].At
	d := Decisions{Limits: m.Spec.Health, Decisions: migration.WhatIf(m.Spec, m.Spec.Health, ms), Recorded: len(ms)}
	v := newDecisionsView(m, d, last)
	if v.Tone != "error" || !strings.Contains(v.Verdict, "went back to the old service at 10:00:02 UTC") || len(v.Stretches) != 1 || v.Stretches[0].Checks != 3 || v.Unknown != 100 {
		t.Errorf("got %+v", v)
	}
	other := m.Spec.Health
	other.MaxErrorRatio = .2
	d = Decisions{Limits: other, Tried: true, Decisions: migration.WhatIf(m.Spec, other, ms), Recorded: len(ms)}
	if v = newDecisionsView(m, d, last.Add(2*time.Second)); v.Tone != "warn" || !strings.Contains(v.Verdict, "would have waited") || v.Unknown != 50 || v.Percent != "20" {
		t.Errorf("got %+v", v)
	}
	d = Decisions{Limits: other, Tried: true, Decisions: migration.WhatIf(m.Spec, other, ms[:2]), Recorded: 2}
	if v = newDecisionsView(m, d, last); v.Tone != "good" || !strings.Contains(v.Verdict, "changed nothing") {
		t.Errorf("got %+v", v)
	}
	if v = newDecisionsView(m, Decisions{Limits: other}, time.Time{}); v.Verdict != "" || v.Stretches != nil {
		t.Errorf("got %+v", v)
	}
	one := newDecisionsView(m, Decisions{Limits: other, Decisions: migration.WhatIf(m.Spec, other, ms[:1]), Recorded: 1}, ms[0].At)
	if strings.Contains(one.Line, "NaN") || one.Verdict == "" {
		t.Errorf("a single check: %+v", one)
	}
}

func TestLimitsToTry(t *testing.T) {
	m, _ := testDecisions()
	for q, want := range map[string]int{"": 0, "max_errors_percent=2.5&max_latency_ratio=3&latency_floor_ms=100": 0, "max_errors_percent=x": 1, "max_errors_percent=NaN": 1,
		"max_errors_percent=101&max_latency_ratio=0.5&latency_floor_ms=-1": 3, "latency_floor_ms=1e300": 1} {
		v, err := url.ParseQuery(q)
		if err != nil {
			t.Fatal(err)
		}
		h, errs := limits(m.Spec, v)
		if len(errs) != want {
			t.Errorf("%q: %v", q, errs)
		}
		if strings.Contains(q, "2.5") && (h.MaxErrorRatio != .025 || h.LatencyFloor.D() != 100*time.Millisecond) {
			t.Errorf("got %+v", h)
		}
	}
}

func TestDecisionsAPI(t *testing.T) {
	e := setup(t, nil)
	m := e.migration()
	_, ms := testDecisions()
	for _, o := range ms {
		if err := e.st.SaveMoment(ctx, m.ID, o); err != nil {
			t.Fatal(err)
		}
	}
	tok := e.token(auth.Viewer, "v@example.com")
	path := "/v1/projects/" + e.project.ID + "/migrations/" + m.ID + "/decisions"
	get := func(query string) (d Decisions) {
		t.Helper()
		code, body := e.req("GET", path+query, tok, "")
		if err := json.Unmarshal([]byte(body), &d); code != 200 || err != nil {
			t.Fatalf("%d %v %s", code, err, body)
		}
		return d
	}
	if d := get(""); d.Tried || d.Recorded != 3 || len(d.Decisions) != 3 || d.Decisions[2].Decision.To != migration.RolledBack || d.Decisions[2].Differs {
		t.Errorf("what happened: %+v", d)
	}
	if d := get("?max_errors_percent=20"); !d.Tried || len(d.Decisions) != 3 || !d.Decisions[2].Differs || d.Decisions[2].With.To != "" {
		t.Errorf("with another limit: %+v", d)
	}
	if after, err := e.st.Migration(ctx, e.project.ID, m.ID); err != nil || after.Version != m.Version || after.Spec.Health != m.Spec.Health {
		t.Errorf("trying limits changed the migration: %+v, %v", after, err)
	}
	if code, body := e.req("GET", path+"?max_errors_percent=500", tok, ""); code != 400 || !strings.Contains(body, "at most 100%") {
		t.Errorf("a bad limit: %d %s", code, body)
	}
}
