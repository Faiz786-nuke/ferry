package migration

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func testSpec() Spec {
	return Spec{
		Legacy: Upstream{"http://old:1"}, Candidate: Upstream{"http://new:1"},
		Routes: []Route{{Method: "GET", Path: "/orders/{id}", ReadOnly: true}},
		Data: &DataMove{SourceRef: "env:FERRY_DSN_A", TargetRef: "env:FERRY_DSN_B",
			CandidateURL: "http://new2:1", DiskConfirmed: true},
	}.WithDefaults()
}

func TestDefaultsAreValid(t *testing.T) {
	if err := testSpec().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]func(*Spec){
		"legacy.url":              func(s *Spec) { s.Legacy.URL = "file:///etc/passwd" },
		"candidate.url":           func(s *Spec) { s.Candidate.URL = "http://user:pw@new" },
		"routes[0].read_only":     func(s *Spec) { s.Routes[0].Method = "POST" },
		"routes[0].path":          func(s *Spec) { s.Routes[0].Path = "/a/{x...}/b" },
		"canary.steps":            func(s *Spec) { s.Canary.Steps = []int{50, 5, 100} },
		"data.source_ref":         func(s *Spec) { s.Data.SourceRef = "postgres://u:p@h/db" },
		"data.target_ref":         func(s *Spec) { s.Data.TargetRef = "file:../../etc/passwd" },
		"data.hold_limit":         func(s *Spec) { s.Data.HoldLimit = Duration(time.Minute) },
		"data.schemas":            func(s *Spec) { s.Data.Schemas = []string{`a"; drop`} },
		"data.disk_confirmed":     func(s *Spec) { s.Data.DiskConfirmed = false },
		"data.candidate_url":      func(s *Spec) { s.Data.CandidateURL = s.Candidate.URL },
		"health.max_error_ratio":  func(s *Spec) { s.Health.MaxErrorRatio = 2 },
		"shadow.sample_percent":   func(s *Spec) { s.Shadow.SamplePercent = 101 },
		"routes[0].form_fields":   func(s *Spec) { s.Routes[0].FormFields = []string{"a b"} },
		"routes[0].ignore_fields": func(s *Spec) { s.Routes[0].IgnoreFields = []string{"a..b"} },
	}
	for field, mutate := range cases {
		s := testSpec()
		mutate(&s)
		found := false
		for _, fe := range FieldErrors(s.Validate()) {
			found = found || fe.Field == field
		}
		if !found {
			t.Errorf("%s: not reported, got %v", field, s.Validate())
		}
	}
}

func TestPartMoves(t *testing.T) {
	has := func(s Spec, field string) bool {
		for _, fe := range FieldErrors(s.Validate()) {
			if fe.Field == field {
				return true
			}
		}
		return false
	}
	for name, mutate := range map[string]func(*Spec){
		"a listed route stays":   func(s *Spec) { s.Routes = append(s.Routes, Route{Method: "POST", Path: "/x", StayOnOld: true}) },
		"unlisted requests stay": func(s *Spec) { s.UnlistedStayOnOld = true },
	} {
		s := testSpec()
		mutate(&s)
		if !s.PartlyMoved() || !has(s, "data") {
			t.Errorf("%s: a database move must be refused, got %v", name, s.Validate())
		}
		s.Data = nil
		if err := s.Validate(); err != nil {
			t.Errorf("%s: without a database move: %v", name, err)
		}
	}
	s := testSpec()
	s.Data, s.Routes[0].StayOnOld = nil, true
	if !has(s, "routes") {
		t.Error("nothing would be compared, so this must be refused")
	}
	if testSpec().PartlyMoved() {
		t.Error("a full move was called partial")
	}
}

func TestSpecJSONRoundTrip(t *testing.T) {
	b, err := json.Marshal(testSpec())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"hold_limit":"3s"`) {
		t.Fatalf("durations should be readable: %s", b)
	}
	var s Spec
	if err := json.Unmarshal(b, &s); err != nil || s.Validate() != nil {
		t.Fatal(err, s.Validate())
	}
}

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func at(p Phase) Migration {
	m := Migration{Phase: p, Spec: testSpec(), PhaseSince: t0}
	m.OnNewData = p == Observing || p == RollingBack
	return m
}

func good() Observation {
	return Observation{Proxies: 1, StepRequests: 1e6, Compared: 1e6,
		Legacy: Side{1000, 0, 20 * time.Millisecond}, Candidate: Side{1000, 0, 20 * time.Millisecond},
		Data: &DataObservation{PreflightOK: true, CopyDone: true, Verified: true}}
}

func TestHappyPathStopsAtApproval(t *testing.T) {
	later := t0.Add(24 * time.Hour)
	m := at(ShadowPhase)
	var seen []string
	for range 20 {
		d := Decide(m, good(), later)
		if d.To == "" {
			break
		}
		if !CanMove(m.Phase, d.To) && d.To != m.Phase {
			t.Fatalf("illegal move %s to %s", m.Phase, d.To)
		}
		m.Phase, m.Step = d.To, d.Step
		seen = append(seen, string(d.To))
	}
	want := "canary canary canary canary canary replicating verifying ready"
	if got := strings.Join(seen, " "); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestCodeOnlySkipsData(t *testing.T) {
	m := at(CanaryPhase)
	m.Spec.Data, m.Step = nil, 4
	if d := Decide(m, good(), t0.Add(time.Hour)); d.To != Observing {
		t.Fatalf("got %+v", d)
	}
}

func TestMissingDataNeverAdvances(t *testing.T) {
	for _, p := range Phases {
		if d := Decide(at(p), Observation{}, t0.Add(1000*time.Hour)); d.To != "" {
			t.Errorf("%s moved to %s with no data", p, d.To)
		}
	}
}

func TestBlocks(t *testing.T) {
	later := t0.Add(24 * time.Hour)
	cases := []struct {
		name  string
		phase Phase
		edit  func(*Migration, *Observation)
	}{
		{"mismatch", ShadowPhase, func(_ *Migration, o *Observation) { o.Mismatched = 1 }},
		{"preflight", ShadowPhase, func(_ *Migration, o *Observation) { o.Data.PreflightOK = false }},
		{"few samples", ShadowPhase, func(_ *Migration, o *Observation) { o.Compared = 3 }},
		{"paused", CanaryPhase, func(m *Migration, _ *Observation) { m.Paused = true }},
		{"stale proxy", CanaryPhase, func(_ *Migration, o *Observation) { o.StaleProxies = 1 }},
		{"no traffic", CanaryPhase, func(_ *Migration, o *Observation) { o.StepRequests = 0 }},
		{"lag", Replicating, func(_ *Migration, o *Observation) { o.Data.LagBytes = 1 << 30 }},
		{"differences", Verifying, func(_ *Migration, o *Observation) { o.Data.Differences = 1 }},
	}
	for _, c := range cases {
		m, o := at(c.phase), good()
		c.edit(&m, &o)
		if d := Decide(m, o, later); d.To != "" {
			t.Errorf("%s: moved to %s", c.name, d.To)
		}
	}
}

func TestAutomaticRollback(t *testing.T) {
	bad := good()
	bad.Recent = []Slot{{Count{1000, 0}, Count{1000, 100}}}
	slow := good()
	slow.Candidate.P95 = time.Second
	breaker := Observation{BreakerOpen: true}
	for name, o := range map[string]Observation{"errors": bad, "latency": slow, "breaker": breaker} {
		for _, p := range []Phase{CanaryPhase, Replicating, Verifying, Ready} {
			m := at(p)
			m.Paused = true // pausing must not disable safety
			if d := Decide(m, o, t0); d.To != RolledBack || d.Reason == "" {
				t.Errorf("%s in %s: got %+v", name, p, d)
			}
		}
		if d := Decide(at(Observing), o, t0); d.To != RollingBack {
			t.Errorf("%s after data move: got %+v", name, d)
		}
		if d := Decide(at(ShadowPhase), o, t0); d.To != "" {
			t.Errorf("%s in shadow must not roll back: %+v", name, d)
		}
	}
}

func TestSharedErrorsDoNotRollBack(t *testing.T) {
	o := good()
	o.Recent = []Slot{{Count{1000, 0}, Count{1000, 1}}, {Count{1000, 50}, Count{1000, 52}}, {Count{1000, 0}, Count{1000, 0}}}
	if d := Decide(at(CanaryPhase), o, t0); d.To != "" {
		t.Fatalf("got %+v", d)
	}
}
