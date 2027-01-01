package migration

import "time"

// State is the part of a migration, besides its settings, that the rules use.
type State struct {
	Phase      Phase     `json:"phase"`
	Step       int       `json:"step"`
	PhaseSince time.Time `json:"phase_since"`
	OnNewData  bool      `json:"on_new_data"`
	Paused     bool      `json:"paused"`
	Baseline   Count     `json:"baseline"`

	BaselineP95 time.Duration `json:"baseline_p95_ns,omitempty"`
}

// State returns what has to be kept to repeat a decision later.
func (m Migration) State() State {
	return State{m.Phase, m.Step, m.PhaseSince, m.OnNewData, m.Paused, m.Baseline, m.BaselineP95}
}

// Moment is one time that Ferry applied its rules, with all that it knew. The
// facts are kept and not just the reason, so other rules can be tried on them.
type Moment struct {
	At          time.Time   `json:"at"`
	State       State       `json:"state"`
	Observation Observation `json:"observation"`
	Decision    Decision    `json:"decision"`
}

// Migration rebuilds the migration as it was.
func (o Moment) Migration(spec Spec) Migration {
	s := o.State
	return Migration{Spec: spec, Phase: s.Phase, Step: s.Step, PhaseSince: s.PhaseSince, OnNewData: s.OnNewData, Paused: s.Paused, Baseline: s.Baseline, BaselineP95: s.BaselineP95}
}

// Outcome is a moment judged again.
type Outcome struct {
	Moment
	// Score is the evidence against the new service, where 1 means go back.
	Score float64 `json:"score"`
	// With is the decision with the other limits. Differs says that they, and not
	// some other change of the settings, would have moved traffic differently.
	With    Decision `json:"with"`
	Differs bool     `json:"differs"`
}

// WhatIf repeats decisions with other limits. It stops after the first one that
// comes out differently: from there on, traffic would have gone another way, and
// nothing recorded says what would have happened then.
func WhatIf(spec Spec, limits Health, ms []Moment) (out []Outcome) {
	other := spec
	other.Health = limits
	for _, x := range ms {
		m, o := x.Migration(other), x.Observation
		if o.BreakerOpen && o.BreakerRun.Errors > 0 && limits.MaxErrorRatio != spec.Health.MaxErrorRatio {
			var e Evidence // would the proxy have stopped?
			e.Add(o.BreakerRun, ExpectedErrors(m.Baseline, limits.MaxErrorRatio), limits.MaxErrorRatio)
			o.BreakerOpen = e.Strong()
		}
		r := Outcome{Moment: x, With: Decide(m, o, x.At)}
		if m.Weight() > 0 {
			r.Score = m.Evidence(o).Worst().Score / EvidenceLimit
			if o.BreakerOpen {
				r.Score = max(r.Score, 1)
			}
		}
		if own := Decide(x.Migration(spec), x.Observation, x.At); same(r.With, own) {
			r.With = x.Decision
		}
		r.Differs = !same(r.With, x.Decision)
		if out = append(out, r); r.Differs {
			return out
		}
	}
	return out
}

// same reports whether two decisions do the same.
func same(a, b Decision) bool { return a.To == b.To && a.Step == b.Step }
