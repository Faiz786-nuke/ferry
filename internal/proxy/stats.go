package proxy

import (
	"strings"
	"sync"
	"time"

	"ferry/internal/migration"
	"ferry/internal/perf"
	"ferry/internal/routing"
	"ferry/internal/store"
)

type sideStats struct {
	reqs, errs int64
	hist       []int64
}

func (s *sideStats) add(ok bool, took time.Duration) {
	if s.hist == nil {
		s.hist = make([]int64, len(store.Buckets)+1)
	}
	s.reqs++
	if !ok {
		s.errs++
	}
	i := 0
	for i < len(store.Buckets) && took > store.Buckets[i] {
		i++
	}
	s.hist[i]++
}

func (s *sideStats) take() store.SideCounts {
	c := store.SideCounts{Requests: s.reqs, Errors: s.errs, Hist: s.hist}
	if c.Hist == nil {
		c.Hist = make([]int64, len(store.Buckets)+1)
	}
	*s = sideStats{}
	return c
}

// stats collects results between reports and runs the local breaker.
type stats struct {
	mu                   sync.Mutex
	legacy, candidate    sideStats
	compared, mismatched int64
	step                 int64 // results from other steps are dropped
	open                 bool
	evidence             migration.Evidence
	tripped              migration.Count // what opened the breaker
	// The old service's failures lately: a moving average over about 100 requests.
	oldSeen int64
	oldBad  float64

	performance map[measured]*perf.Results
	answers     map[string]*store.Comparison // by route
}

type measured struct {
	stage         perf.Stage
	method, route string
	isNew         bool
}

func (s *stats) record(cfg *routing.Config, route *migration.Route, candidate, ok bool, took time.Duration) (tripped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cfg.Measure != "" {
		k := measured{cfg.Measure, route.Method, route.Path, candidate}
		if s.performance[k] == nil {
			if s.performance == nil {
				s.performance = map[measured]*perf.Results{}
			}
			s.performance[k] = &perf.Results{}
		}
		s.performance[k].Add(ok, took)
	}
	if cfg.StepVersion != s.step {
		return false
	}
	if !candidate {
		s.legacy.add(ok, took)
		s.oldSeen++
		s.oldBad += (bad(ok) - s.oldBad) / 100
		return false
	}
	s.candidate.add(ok, took)
	expected := cfg.Breaker.Expected
	if s.oldSeen >= cfg.Breaker.MinRequests { // both may be failing for the same reason
		expected = max(expected, s.oldBad)
	}
	s.evidence.Add(migration.Count{Requests: 1, Errors: int64(bad(ok))}, expected, cfg.Breaker.MaxErrorRatio)
	if !s.open && cfg.Fallback && s.evidence.Strong() {
		s.open, s.tripped = true, s.evidence.Worst().Run
		return true
	}
	return false
}

func bad(ok bool) float64 {
	if ok {
		return 0
	}
	return 1
}

// begin forgets unsent results when a new step starts.
func (s *stats) begin(step int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if step != s.step {
		s.step, s.legacy, s.candidate, s.compared, s.mismatched = step, sideStats{}, sideStats{}, 0, 0
		s.oldSeen, s.oldBad, s.answers = 0, 0, nil
	}
}

// maxKinds limits what one route can add to a report.
const maxKinds = 20

// comparison counts one compared answer. Kinds says how it differs, if it does.
func (s *stats) comparison(cfg *routing.Config, route *migration.Route, kinds []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cfg.StepVersion != s.step {
		return
	}
	s.compared++
	if len(kinds) > 0 {
		s.mismatched++
	}
	if !cfg.Explain {
		return
	}
	name := route.Method + " " + route.Path
	a := s.answers[name]
	if a == nil {
		if s.answers == nil {
			s.answers = map[string]*store.Comparison{}
		}
		a = &store.Comparison{Route: name}
		s.answers[name] = a
	}
	a.Compared++
	if len(kinds) == 0 {
		return
	}
	a.Mismatched++
	if a.Kinds == nil {
		a.Kinds = map[string]int64{}
	}
	for _, k := range kinds {
		if a.Kinds[k] == 0 && len(a.Kinds) >= maxKinds {
			continue
		}
		a.Kinds[k]++
	}
}

func (s *stats) isOpen() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.open }

// reset closes the breaker. Only a move to no new-service traffic does this, so
// a proxy never starts trusting a failing service again by itself.
func (s *stats) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open, s.evidence, s.tripped = false, migration.Evidence{}, migration.Count{}
}

func (s *stats) takePerformance() (rows []perf.Row) {
	s.mu.Lock()
	taken := s.performance
	s.performance = nil
	s.mu.Unlock()
	for k, r := range taken {
		rows = append(rows, perf.Row{Stage: k.stage, Route: strings.TrimSpace(k.method + " " + k.route), New: k.isNew, Results: *r})
	}
	return rows
}

func (s *stats) take(r *store.Report) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.Legacy, r.Candidate, r.BreakerOpen, r.BreakerRun = s.legacy.take(), s.candidate.take(), s.open, s.tripped
	r.Compared, r.Mismatched = s.compared, s.mismatched
	s.compared, s.mismatched = 0, 0
	for _, a := range s.answers {
		r.Answers = append(r.Answers, *a)
	}
	s.answers = nil
}
