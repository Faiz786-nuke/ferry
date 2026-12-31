package httpapi

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ferry/internal/migration"
)

// Decisions is the replay of a migration with some limits.
type Decisions struct {
	Limits migration.Health `json:"limits"`
	// Tried says that Limits are not the migration's own.
	Tried     bool                `json:"tried"`
	Decisions []migration.Outcome `json:"decisions"`
	// Recorded counts all decisions. A replay ends at the first that differs.
	Recorded int `json:"recorded"`
}

// limits reads the limits to try. The errors are for people.
func limits(spec migration.Spec, q url.Values) (h migration.Health, errs []string) {
	h = spec.Health
	number := func(name, label string, set func(float64)) {
		if q.Get(name) == "" {
			return
		}
		f, err := strconv.ParseFloat(q.Get(name), 64)
		if err != nil || math.IsNaN(f) || math.Abs(f) > 1e6 {
			errs = append(errs, label+" must be a number")
			return
		}
		set(f)
	}
	number("max_errors_percent", "The rise in failures", func(f float64) { h.MaxErrorRatio = f / 100 })
	number("max_latency_ratio", "How many times slower", func(f float64) { h.MaxLatencyRatio = f })
	number("latency_floor_ms", "The response time", func(f float64) { h.LatencyFloor = migration.Duration(f * float64(time.Millisecond)) })
	names := map[string]string{"health.max_error_ratio": "The rise in failures must be above 0% and at most 100%",
		"health.max_latency_ratio": "How many times slower must be between 1 and 100", "health.latency_floor": "The response time must be between 0 and 60,000 ms"}
	spec.Health = h
	for _, f := range migration.FieldErrors(spec.Validate()) {
		if strings.HasPrefix(f.Field, "health.") {
			errs = append(errs, names[f.Field])
		}
	}
	return h, errs
}

func (s *Server) replay(r *http.Request, project, id string) (m migration.Migration, d Decisions, last time.Time, errs []string, err error) {
	if m, err = s.Store.Migration(r.Context(), project, id); err != nil {
		return m, d, last, nil, err
	}
	if d.Limits, errs = limits(m.Spec, r.URL.Query()); errs != nil {
		d.Limits = m.Spec.Health
	}
	d.Tried = d.Limits != m.Spec.Health
	ms, err := s.Store.Moments(r.Context(), m.ID)
	if err != nil {
		return m, d, last, nil, err
	}
	if d.Recorded = len(ms); len(ms) > 0 {
		last = ms[len(ms)-1].At
	}
	if d.Tried {
		d.Decisions = migration.WhatIf(m.Spec, d.Limits, ms)
		return m, d, last, errs, nil
	}
	for i := range ms { // what happened, even if the limits have changed since
		o := migration.WhatIf(m.Spec, d.Limits, ms[i:i+1])[0]
		o.With, o.Differs = o.Decision, false
		d.Decisions = append(d.Decisions, o)
	}
	return m, d, last, errs, nil
}

func (s *Server) listDecisions(w http.ResponseWriter, r *http.Request, c *call) error {
	_, d, _, errs, err := s.replay(r, c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	if errs != nil {
		return badRequest(strings.Join(errs, ". "))
	}
	for i := range d.Decisions {
		d.Decisions[i].Observation.Recent = nil // long, and summed up by the score
	}
	return reply(w, 200, d)
}

// stretch is the time a migration spent in one step, up to the decision that
// ended it.
type stretch struct {
	From, To  time.Time
	Phase     migration.Phase
	Weight    int
	Checks    int
	Highest   float64 // evidence
	Last      migration.Outcome
	Old       migration.Count // what is normal
	Now       bool            // no decision has ended it yet
	Went      string          // good, error or idle
	Decision  string
	X, Width  float64 // in the chart, in percent
	ShowLabel bool
}

type decisionsView struct {
	Migration migration.Migration
	D         Decisions
	Errors    []string
	Verdict   string
	Detail    string
	Tone      string
	Stretches []stretch
	Line      string // 1000 wide, 100 high
	LimitY    float64
	Unknown   float64 // percent from where nothing is known
	Start     time.Time
	End       time.Time
	Percent   string
	Slower    string
	Floor     string
}

func decided(spec migration.Spec, d migration.Decision) (what, tone string) {
	switch d.To {
	case "":
		return "Stayed", "idle"
	case migration.RolledBack, migration.RollingBack:
		return "Went back to the old service", "error"
	case migration.CanaryPhase:
		return fmt.Sprintf("Moved %d%% of the traffic", spec.Canary.Steps[min(d.Step, len(spec.Canary.Steps)-1)]), "good"
	}
	return phaseNames[d.To], "good"
}

func plain(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func newDecisionsView(m migration.Migration, d Decisions, last time.Time) decisionsView {
	h := d.Limits
	v := decisionsView{Migration: m, D: d, Tone: "idle", Percent: plain(math.Round(h.MaxErrorRatio*1e8) / 1e6), Slower: plain(h.MaxLatencyRatio),
		Floor: plain(float64(h.LatencyFloor) / float64(time.Millisecond)), Unknown: 100}
	if len(d.Decisions) == 0 {
		return v
	}
	v.Start, v.End = d.Decisions[0].At, last
	x := func(t time.Time) float64 {
		if !v.End.After(v.Start) {
			return 0
		}
		return math.Round(1e4*float64(t.Sub(v.Start))/float64(v.End.Sub(v.Start))) / 100
	}
	top := 1.25
	for _, o := range d.Decisions {
		top = max(top, o.Score*1.1)
	}
	y := func(score float64) float64 { return math.Round(990*(1-score/top)) / 10 } // a little above the edge
	v.LimitY = y(1)
	var line strings.Builder
	var cur *stretch
	for i, o := range d.Decisions {
		fmt.Fprintf(&line, "%c%g %g", "ML"[min(i, 1)], x(o.At)*10, y(o.Score))
		if cur == nil || !cur.Now || cur.Phase != o.State.Phase || cur.Last.State.Step != o.State.Step {
			v.Stretches = append(v.Stretches, stretch{From: o.At, Phase: o.State.Phase, Weight: o.Migration(m.Spec).Weight(), Now: true})
			cur = &v.Stretches[len(v.Stretches)-1]
		}
		cur.To, cur.Last, cur.Checks, cur.Highest = o.At, o, cur.Checks+1, max(cur.Highest, o.Score)
		cur.Old = o.State.Baseline.Plus(o.Observation.StepLegacy)
		cur.Now = o.With.To == "" && !o.Differs
		cur.Decision, cur.Went = decided(m.Spec, o.With)
	}
	v.Line = line.String()
	labelled := math.Inf(-1)
	for i := range v.Stretches {
		s := &v.Stretches[i]
		s.X = x(s.From)
		end := x(s.To)
		if i+1 < len(v.Stretches) {
			end = x(v.Stretches[i+1].From)
		}
		s.Width = max(0, end-s.X)
		if s.ShowLabel = s.X-labelled >= 12 && s.X <= 88; s.ShowLabel {
			labelled = s.X
		}
	}

	o := d.Decisions[len(d.Decisions)-1]
	what, tone := decided(m.Spec, o.With)
	at := o.At.UTC().Format("15:04:05 UTC")
	switch {
	case o.Differs:
		v.Unknown, v.Tone = x(o.At), "warn"
		real, _ := decided(m.Spec, o.Decision)
		if o.With.To == "" {
			v.Verdict = "With these limits, Ferry would have waited at " + at + "."
		} else {
			v.Verdict = "With these limits, Ferry would have decided differently at " + at + ": " + strings.ToLower(what[:1]) + what[1:] + "."
		}
		v.Detail = "Reason: " + o.With.Reason + ". What really happened: " + strings.ToLower(real[:1]) + real[1:] + ". Nobody can know what would have come next, so the replay stops there."
	case d.Tried:
		v.Tone = "good"
		v.Verdict = "These limits would have changed nothing."
		v.Detail = fmt.Sprintf("Ferry would have made all %s decisions the same way.", num(d.Recorded))
	case tone == "error":
		v.Tone, v.Verdict, v.Detail = tone, "Ferry went back to the old service at "+at+".", "Reason: "+o.With.Reason+"."
	default:
		highest := 0.0
		for _, s := range v.Stretches {
			highest = max(highest, s.Highest)
		}
		v.Tone = "good"
		v.Verdict = "Ferry has had no reason to go back."
		v.Detail = fmt.Sprintf("It checked %s times. The evidence against the new service reached %.0f%% of what it takes.", num(d.Recorded), highest*100)
	}
	return v
}

func (s *Server) pageDecisions(w http.ResponseWriter, r *http.Request, c *call) error {
	m, d, last, errs, err := s.replay(r, c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	v := newDecisionsView(m, d, last)
	v.Errors = errs
	status := 200
	if errs != nil {
		status = 422
	}
	return s.renderMigration(w, r, c, status, "decisions", m, "Decisions", v)
}
