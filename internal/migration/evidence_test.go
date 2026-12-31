package migration

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
	"time"
)

// Whole rollouts with the default steps at 200 requests per second. The old
// service's share of failures is measured first, as in a real move.
func TestRollouts(t *testing.T) {
	const runs = 200
	h := Spec{}.WithDefaults().Health
	for _, c := range []struct {
		old, new float64
		measured int64
		most     int // failures of the new service before going back, in 95% of the runs. 0: must finish
	}{
		{.0005, .0005, 1e3, 0}, {.001, .001, 1e3, 0}, {.001, .001, 1e5, 0}, {.01, .01, 1e5, 0},
		{.001, .02, 1e5, 14}, {.001, .05, 1e5, 10}, {.001, 1, 1e3, 8}, {.001, 1, 1e5, 4}, {.03, 1, 1e5, 13},
	} {
		t.Run(fmt.Sprintf("old %g new %g measured on %d", c.old, c.new, c.measured), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(7, uint64(c.measured))) //nolint:gosec // the same rollouts every time
			finished := 0
			var failed []int
			for range runs {
				base := Count{Requests: c.measured}
				for range c.measured {
					if r.Float64() < c.old {
						base.Errors++
					}
				}
				var e Evidence
				n := 0
				for left := 200 * 600 * (1 + 5 + 25 + 50 + 100) / 100; left > 0 && !e.Strong(); left-- {
					x := Count{Requests: 1}
					if r.Float64() < c.new {
						x.Errors = 1
						n++
					}
					e.Add(x, ExpectedErrors(base, h.MaxErrorRatio), h.MaxErrorRatio)
				}
				if !e.Strong() {
					finished++
				}
				failed = append(failed, n)
			}
			sort.Ints(failed)
			p95 := failed[runs*95/100]
			t.Logf("%d of %d finished, 95%% had at most %d failures", finished, runs, p95)
			if c.most == 0 && finished < runs*99/100 {
				t.Errorf("only %d of %d healthy rollouts finished", finished, runs)
			}
			if c.most > 0 && (finished > 0 || p95 > c.most) {
				t.Errorf("%d bad rollouts finished, and going back took %d failures, want at most %d", finished, p95, c.most)
			}
		})
	}
}

func TestOneFailureIsNotEvidence(t *testing.T) {
	for n := range int64(100) {
		o := good()
		o.Recent = []Slot{{New: Count{n + 1, 1}}}
		if d := Decide(at(CanaryPhase), o, t0); d.To != "" {
			t.Fatalf("1 failure in %d requests: %+v", n+1, d)
		}
	}
}

func TestSuspicionWaits(t *testing.T) {
	o := good()
	o.StepLegacy, o.Recent = Count{1e5, 100}, []Slot{{New: Count{500, 6}}}
	m := at(CanaryPhase)
	if d := Decide(m, o, t0.Add(time.Hour)); d.To != "" || !strings.HasPrefix(d.Reason, "waiting: 6 of 500") {
		t.Errorf("moved more traffic while failures were unexplained: %+v", d)
	}
	o.Recent = append(o.Recent, Slot{New: Count{5000, 5}})
	if d := Decide(m, o, t0.Add(time.Hour)); d.To != CanaryPhase {
		t.Errorf("good results must clear it: %+v", d)
	}
}

func TestEvidenceForgetsGoodAndSharedResults(t *testing.T) {
	m := at(CanaryPhase)
	o := good()
	o.Recent = []Slot{{New: Count{1e6, 0}}, {New: Count{20, 20}}}
	if d := Decide(m, o, t0); d.To != RolledBack {
		t.Errorf("a good past hid a new problem: %+v", d)
	}
	o.Recent = []Slot{{Old: Count{500, 500}, New: Count{500, 500}}, {Old: Count{500, 0}, New: Count{500, 0}}}
	if d := Decide(m, o, t0); d.To != "" {
		t.Errorf("a failure of both services counted against the new one: %+v", d)
	}
	o.Recent = []Slot{{New: Count{100, 100}}}
	m.Spec.Health.MaxErrorRatio = 1
	if d := Decide(m, o, t0); d.To != "" {
		t.Errorf("errors were to be ignored: %+v", d)
	}
}

func TestAdvanceKeepsWhatIsNormal(t *testing.T) {
	m := at(ShadowPhase)
	o := good()
	o.StepLegacy = Count{10_000, 300}
	m.Advance(Decision{To: CanaryPhase, Reason: "x"}, o)
	o.StepLegacy = Count{5000, 100}
	m.Advance(Decision{To: CanaryPhase, Step: 1}, o)
	if m.Step != 1 || m.Baseline != (Count{15_000, 400}) {
		t.Fatalf("got %+v", m)
	}
	// 3% was normal, so 3% is fine later, when the old service gets no requests.
	o.StepLegacy, o.Recent = Count{}, []Slot{{New: Count{10_000, 270}}}
	if d := Decide(m, o, t0); d.To == RolledBack {
		t.Fatalf("got %+v", d)
	}
}

func TestWhatIf(t *testing.T) {
	spec := testSpec()
	spec.Canary.StepMinReqs = 1e9 // stay on this step
	moment := func(i int, results Count, breaker bool) Moment {
		m, o := at(CanaryPhase), good()
		m.Spec = spec
		o.StepLegacy, o.Recent = Count{1e5, 100}, []Slot{{New: results}}
		if breaker {
			o.BreakerOpen, o.BreakerRun = true, results
		}
		now := t0.Add(time.Duration(i) * time.Second)
		return Moment{now, m.State(), o, Decide(m, o, now)}
	}
	for _, breaker := range []bool{false, true} {
		ms := []Moment{moment(0, Count{1000, 0}, false), moment(1, Count{1e5, 250}, false), moment(2, Count{1000, 40}, breaker)}
		if ms[1].Decision.To != "" || ms[2].Decision.To != RolledBack {
			t.Fatalf("got %+v", ms)
		}
		same := WhatIf(spec, spec.Health, ms)
		if len(same) != 3 || same[2].Differs || same[2].Score < 1 || same[0].Score != 0 {
			t.Errorf("the same limits must repeat history: %+v", same)
		}
		lax, strict := spec.Health, spec.Health
		lax.MaxErrorRatio, strict.MaxErrorRatio = .2, .001
		if out := WhatIf(spec, lax, ms); len(out) != 3 || !out[2].Differs || out[2].With.To != "" {
			t.Errorf("a higher limit would have continued: %+v", out)
		}
		if out := WhatIf(spec, strict, ms); len(out) != 2 || out[1].With.To != RolledBack {
			t.Errorf("a lower limit would have stopped sooner, and nothing is known after that: %+v", out)
		}
	}
}

func TestWhatIfBlamesOnlyTheLimits(t *testing.T) {
	m, o, now := at(CanaryPhase), good(), t0.Add(time.Hour)
	ms := []Moment{{now, m.State(), o, Decide(m, o, now)}}
	if ms[0].Decision.To != CanaryPhase {
		t.Fatalf("got %+v", ms[0].Decision)
	}
	later := m.Spec // somebody made the steps longer afterwards
	later.Canary.StepMinTime = Duration(24 * time.Hour)
	other := later.Health
	other.MaxErrorRatio = .05
	if out := WhatIf(later, other, ms); out[0].Differs || out[0].With != ms[0].Decision {
		t.Errorf("got %+v", out[0])
	}
}

func FuzzEvidence(f *testing.F) {
	f.Add(int64(100), int64(1), .001, .01)
	f.Fuzz(func(t *testing.T, n, bad int64, expected, increase float64) {
		if n < 0 || bad < 0 || bad > n || !(expected >= 0 && expected <= 1) || !(increase >= 1e-9 && increase <= 1) {
			return
		}
		var e Evidence
		e.Add(Count{n, bad}, expected, increase)
		if s := e.Worst().Score; !(s >= 0) || (bad == 0 && s > 0) {
			t.Fatalf("score %v", s)
		}
	})
}
