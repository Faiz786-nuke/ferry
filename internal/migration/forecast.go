package migration

import (
	"fmt"
	"strings"
	"time"
)

// Need is one thing the current step waits for.
type Need struct {
	Name   string  `json:"name"`
	Detail string  `json:"detail,omitempty"`
	Share  float64 `json:"share"` // how much of it is there, up to 1
	Met    bool    `json:"met"`
	// Blocked means that waiting doesn't help. A person has to do something.
	Blocked bool `json:"blocked,omitempty"`
}

// Forecast says what has to happen before the next step, and how long that
// takes if everything stays as it is. It explains Decide and never replaces it.
type Forecast struct {
	Needs []Need `json:"needs"`
	// NextIn is zero if it can't be known, for example because a person decides.
	NextIn Duration `json:"next_in,omitempty"`
	// AllIn is when the new service could answer everyone, at the earliest.
	AllIn Duration `json:"all_in,omitempty"`
}

// Predict lists the needs of the current step.
func Predict(m Migration, o Observation, now time.Time) (f Forecast) {
	if m.Phase == Draft || m.Phase == Cutover || m.Phase == RollingBack || m.Phase.Terminal() {
		return f
	}
	age := max(0, now.Sub(m.PhaseSince))
	longest, known := time.Duration(0), true
	yes := func(name, detail string, met, blocked bool) {
		n := Need{Name: name, Detail: detail, Met: met, Blocked: blocked && !met}
		if met {
			n.Share = 1
		} else {
			known = false
		}
		f.Needs = append(f.Needs, n)
	}
	lasts := func(name string, want time.Duration) {
		left := max(0, want-age)
		n := Need{Name: name, Met: left == 0, Share: 1, Detail: "at least " + long(want)}
		if left > 0 {
			n.Share = float64(age) / float64(want)
		}
		longest = max(longest, left)
		f.Needs = append(f.Needs, n)
	}
	count := func(name string, have, want int64) {
		n := Need{Name: name, Met: have >= want, Share: 1, Detail: fmt.Sprintf("%d of at least %d", have, want)}
		if have >= want {
			n.Detail = fmt.Sprintf("at least %d", want)
		}
		if !n.Met {
			n.Share = float64(have) / float64(want)
			if have == 0 {
				known = false
			} else {
				longest = max(longest, time.Duration(float64(age)*float64(want-have)/float64(have)))
			}
		}
		f.Needs = append(f.Needs, n)
	}

	if m.Paused {
		yes("Resume the migration", "a person paused it", false, true)
	}
	if m.Phase != Observing {
		detail := fmt.Sprintf("%d reporting", o.Proxies)
		if o.Proxies < m.Spec.MinProxies {
			detail = fmt.Sprintf("%d of %d reporting", o.Proxies, m.Spec.MinProxies)
		} else if o.StaleProxies > 0 {
			detail = fmt.Sprintf("%d quiet or out of date", o.StaleProxies)
		}
		yes("Proxies up to date", detail, o.Proxies >= m.Spec.MinProxies && o.StaleProxies == 0, false)
		if m.Weight() > 0 {
			e := m.Evidence(o)
			yes("No suspicious failures", "", !e.Suspicious(), false)
		}
	}
	switch m.Phase {
	case ShadowPhase:
		sh := m.Spec.Shadow
		count("Answers compared", o.Compared, sh.MinCompared)
		differ := Count{Requests: o.Compared, Errors: o.Mismatched}.Ratio()
		yes("Answers match", fmt.Sprintf("%.2f%% differ, limit is %.2f%%", differ*100, sh.MaxMismatchRatio*100), differ <= sh.MaxMismatchRatio, true)
		lasts("Time to compare", sh.MinDuration.D())
		if m.Spec.Data != nil {
			yes("Databases ready to copy", "", o.Data != nil && o.Data.PreflightOK, true)
		}
	case CanaryPhase:
		count("Requests to the new service", o.StepRequests, m.Spec.Canary.StepMinReqs)
		lasts("Time at this share", m.Spec.Canary.StepMinTime.D())
	case Replicating:
		yes("Existing rows copied", "", o.Data != nil && o.Data.CopyDone, false)
		yes("New changes caught up", "", o.Data != nil && o.Data.CopyDone && o.Data.LagBytes <= m.Spec.Data.MaxLagBytes, false)
	case Verifying:
		done := o.Data != nil && o.Data.Verified
		yes("Every row compared", "", done, false)
		if done {
			yes("All rows match", fmt.Sprintf("%d differ", o.Data.Differences), o.Data.Differences == 0, true)
		}
	case Ready:
		yes("A person requests the switch", m.RequestedBy, m.RequestedBy != "", true)
		yes("Someone else approves it", "", false, true)
	case Observing:
		lasts("Time to observe", m.Spec.Observe.D())
		yes("A person finishes the migration", "", false, true)
		return f
	}
	if !known {
		return f
	}
	f.NextIn = Duration(max(longest, time.Second))
	steps := m.Spec.Canary.Steps
	switch {
	case m.Phase == ShadowPhase:
		f.AllIn = f.NextIn + Duration(len(steps)-1)*m.Spec.Canary.StepMinTime
	case m.Phase == CanaryPhase && m.Step < len(steps)-1:
		f.AllIn = f.NextIn + Duration(len(steps)-2-m.Step)*m.Spec.Canary.StepMinTime
	}
	return f
}

// long writes 10m0s as 10m, and 1h0m0s as 1h.
func long(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// Met reports whether nothing is missing.
func (f Forecast) Met() bool {
	for _, n := range f.Needs {
		if !n.Met {
			return false
		}
	}
	return true
}
