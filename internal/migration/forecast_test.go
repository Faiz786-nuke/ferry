package migration

import (
	"math/rand/v2"
	"testing"
	"time"
)

// The forecast must agree with the rules: a step moves on exactly when its
// needs are met.
func TestForecastAgreesWithTheRules(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	now := time.Now()
	moved, stayed := 0, 0
	for range 50000 {
		m := Migration{Phase: []Phase{ShadowPhase, CanaryPhase, Replicating, Verifying, Ready, Observing}[r.IntN(6)], PhaseSince: now.Add(-time.Duration(r.IntN(1800)) * time.Second)}
		m.Spec = Spec{}.WithDefaults()
		m.Spec.Observe = Duration(20 * time.Minute)
		if r.IntN(2) == 0 || m.Phase == Replicating || m.Phase == Verifying || m.Phase == Ready {
			m.Spec.Data = &DataMove{MaxLagBytes: 1000}
		}
		m.Paused = r.IntN(8) == 0
		m.Step = r.IntN(len(m.Spec.Canary.Steps))
		if r.IntN(2) == 0 {
			m.RequestedBy = "a@example.com"
		}
		o := Observation{Proxies: r.IntN(4), StaleProxies: max(0, r.IntN(4)-2), Compared: r.Int64N(3 * m.Spec.Shadow.MinCompared), StepRequests: r.Int64N(3 * m.Spec.Canary.StepMinReqs)}
		if o.Compared > 0 && r.IntN(3) == 0 {
			o.Mismatched = r.Int64N(o.Compared)
		}
		if r.IntN(3) == 0 {
			o.Recent = []Slot{{New: Count{Requests: 100, Errors: r.Int64N(6)}}}
		}
		if r.IntN(4) > 0 {
			o.Data = &DataObservation{PreflightOK: r.IntN(3) > 0, CopyDone: r.IntN(3) > 0, LagBytes: r.Int64N(2000), Verified: r.IntN(3) > 0, Differences: max(0, r.Int64N(4)-2)}
		}
		d, f := Decide(m, o, now), Predict(m, o, now)
		if d.To == RolledBack || d.To == RollingBack {
			continue // Ferry goes back, whatever the step waits for
		}
		if (d.To != "") != f.Met() {
			t.Fatalf("decided %+v, but the needs are %+v\n%+v\n%+v", d, f.Needs, m, o)
		}
		if d.To != "" {
			moved++
		} else {
			stayed++
		}
		for _, n := range f.Needs {
			if n.Share < 0 || n.Share > 1 || (n.Met && n.Blocked) || (n.Share == 1) != n.Met {
				t.Fatalf("impossible need %+v", n)
			}
		}
	}
	if moved < 500 || stayed < 500 {
		t.Fatalf("not much was tested: %d moved, %d stayed", moved, stayed)
	}
}

func TestForecastTimes(t *testing.T) {
	now := time.Now()
	m := Migration{Phase: CanaryPhase, Step: 1, PhaseSince: now.Add(-4 * time.Minute), Spec: Spec{}.WithDefaults()}
	o := Observation{Proxies: 5, StepRequests: 500}
	f := Predict(m, o, now) // steps of 10 minutes at 1, 5, 25, 50 and 100%
	if f.NextIn.D() != 6*time.Minute || f.AllIn.D() != 26*time.Minute {
		t.Fatal(f.NextIn.D(), f.AllIn.D())
	}
	o.StepRequests = 20 // in 4 minutes, so the other 80 take 16
	if f = Predict(m, o, now); f.NextIn.D() != 16*time.Minute {
		t.Fatal(f.NextIn.D())
	}
	for _, change := range []func(){func() { o.StepRequests = 0 }, func() { m.Paused = true }, func() { o.StepRequests, o.StaleProxies, m.Paused = 500, 1, false }} {
		change()
		if f = Predict(m, o, now); f.NextIn != 0 || f.AllIn != 0 {
			t.Fatalf("a time that can't be known: %+v", f)
		}
	}
}
