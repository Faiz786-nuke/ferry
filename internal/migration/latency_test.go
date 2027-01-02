package migration

import (
	"strings"
	"testing"
	"time"
)

// Once everybody uses the new service, nothing is left to compare it with. What
// was normal before then has to do.
func TestSlownessAfterTheMove(t *testing.T) {
	const ms = time.Millisecond
	m := at(CanaryPhase)
	m.Advance(Decision{To: CanaryPhase, Step: 1}, Observation{Legacy: Side{1000, 0, 100 * ms}})
	m.Advance(Decision{To: CanaryPhase, Step: 2}, Observation{Legacy: Side{1000, 0, 50 * ms}})
	m.Advance(Decision{To: CanaryPhase, Step: 3}, Observation{Legacy: Side{3, 0, 9 * time.Second}})
	if m.BaselineP95 != 100*ms {
		t.Fatalf("want the slowest p95 that is based on enough requests, got %s", m.BaselineP95)
	}
	for _, c := range []struct {
		name string
		old  Side
		now  time.Duration // in the last window
		low  time.Duration // in every one of the last windows
		back bool
	}{
		{"as before", Side{}, 100 * ms, 100 * ms, false},
		{"slow in every window", Side{}, 250 * ms, 250 * ms, true},
		{"slow once", Side{}, 5 * time.Second, 100 * ms, false},
		{"not known for long enough", Side{}, 5 * time.Second, 0, false},
		{"a little slower", Side{}, 200 * ms, 200 * ms, false},
		{"both slow, so it isn't the new one's fault", Side{1000, 0, 5 * time.Second}, 5 * time.Second, 0, false},
	} {
		for _, p := range []Phase{CanaryPhase, Replicating, Verifying, Ready, Observing} {
			n, o := m, good()
			n.Phase, n.OnNewData = p, p == Observing
			o.Legacy, o.Candidate.P95, o.SteadyP95 = c.old, c.now, c.low
			d := Decide(n, o, t0)
			back := d.To == RolledBack || d.To == RollingBack
			if back != c.back || (back && !strings.Contains(d.Reason, "stayed at 250ms")) {
				t.Errorf("%s in %s: %+v", c.name, p, d)
			}
			// A record of the decision must be enough to repeat it.
			if again := Decide((Moment{State: n.State()}).Migration(n.Spec), o, t0); again != d {
				t.Errorf("%s in %s: repeated as %+v", c.name, p, again)
			}
		}
	}
	// Without a past, for example after an upgrade, nothing can be said.
	n, o := at(Observing), good()
	o.Legacy, o.SteadyP95 = Side{}, time.Minute
	if d := Decide(n, o, t0); d.To != "" {
		t.Errorf("judged without anything to compare with: %+v", d)
	}
}
