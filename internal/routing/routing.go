// Package routing turns migration state into the only instructions a proxy
// needs, and decides which service handles a request.
package routing

import (
	"hash/fnv"
	"net/url"
	"strings"
	"time"

	"ferry/internal/migration"
	"ferry/internal/perf"
)

// Config is everything a proxy knows about a migration.
type Config struct {
	MigrationID   string          `json:"migration_id"`
	Version       int64           `json:"version"`
	StepVersion   int64           `json:"step_version"`
	Phase         migration.Phase `json:"phase"`
	LegacyURL     string          `json:"legacy_url"`
	CandidateURL  string          `json:"candidate_url"`
	Weight        int             `json:"weight"`
	ShadowPercent int             `json:"shadow_percent"`
	// Fallback allows the old service to answer when the new one fails. It is
	// false once the old database may be out of date.
	Fallback bool              `json:"fallback"`
	Hold     *migration.Hold   `json:"hold,omitempty"`
	Routes   []migration.Route `json:"routes"`
	// UnlistedStayOnOld keeps requests that match no route on the old service.
	UnlistedStayOnOld bool `json:"unlisted_stay_on_old,omitempty"`

	// Measure is the stage to report performance for. A control plane of an
	// earlier version leaves it empty, and then nothing is measured.
	Measure perf.Stage `json:"measure,omitempty"`

	// Explain asks for what differs, by route. A control plane of an earlier
	// version doesn't, because it would refuse the reports.
	Explain bool `json:"explain,omitempty"`

	Sticky  migration.Sticky `json:"sticky"`
	Breaker Breaker          `json:"breaker"`

	old, new *url.URL
}

// Prepare reads the addresses once instead of for every request.
func (c *Config) Prepare() (err error) {
	if c.old, err = url.Parse(c.LegacyURL); err == nil {
		c.new, err = url.Parse(c.CandidateURL)
	}
	return err
}

// Old is the address of the old service. New is the one in use of the new
// service. Both are nil before Prepare, and mustn't be changed.
func (c *Config) Old() *url.URL { return c.old }

// New is the address of the new service.
func (c *Config) New() *url.URL { return c.new }

// Breaker makes a proxy stop using the new service on its own.
type Breaker struct {
	MinRequests   int64   `json:"min_requests"`
	MaxErrorRatio float64 `json:"max_error_ratio"`
	// Expected is the share of requests that normally fail on the old service.
	Expected float64 `json:"expected"`
	// Window is only for proxies of an earlier version, which need it.
	Window time.Duration `json:"window_ns"`
}

// FromMigration computes the config for the current state.
func FromMigration(m migration.Migration) Config {
	c := Config{
		MigrationID: m.ID, Version: m.Version, StepVersion: m.StepVersion, Phase: m.Phase,
		LegacyURL: m.Spec.Legacy.URL, CandidateURL: m.Spec.Candidate.URL, Weight: m.Weight(),
		Fallback: !m.OnNewData && m.Phase != migration.Finalised,
		Hold:     m.Hold, Routes: m.Spec.Routes, UnlistedStayOnOld: m.Spec.UnlistedStayOnOld, Sticky: m.Spec.Sticky,
		Breaker: Breaker{Window: m.Spec.Health.Window.D(), MinRequests: m.Spec.Health.MinRequests, MaxErrorRatio: m.Spec.Health.MaxErrorRatio,
			Expected: migration.ExpectedErrors(m.Baseline, m.Spec.Health.MaxErrorRatio)},
	}
	c.Measure = stage(m.Phase)
	if m.OnNewData && m.Spec.Data != nil {
		c.CandidateURL = m.Spec.Data.CandidateURL
	}
	if m.Phase == migration.ShadowPhase || m.Phase == migration.CanaryPhase {
		c.ShadowPercent, c.Explain = m.Spec.Shadow.SamplePercent, true
	}
	return c
}

func stage(p migration.Phase) perf.Stage {
	switch p {
	case migration.Draft, migration.ShadowPhase:
		return perf.Before
	case migration.Observing:
		return perf.After
	case migration.Finalised, migration.RolledBack:
		return "" // the report is complete
	}
	return perf.During
}

// Stays reports whether requests for a route, or for none, never leave the old service.
func (c *Config) Stays(r *migration.Route) bool {
	if r == nil {
		return c.UnlistedStayOnOld
	}
	return r.StayOnOld
}

// Bucket maps a user to a stable position from 0 to 99. The migration ID is
// included so that the same users aren't first in every migration.
func Bucket(migrationID, key string) int {
	h := fnv.New64a()
	_, _ = h.Write([]byte(migrationID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(key))
	x := h.Sum64() // mix, because FNV alone spreads short keys poorly
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return int(x % 100)
}

// Match returns the first matching route, or nil.
func Match(routes []migration.Route, method, path string) *migration.Route {
	for i := range routes {
		if routes[i].Method == method && matchPath(routes[i].Path, path) {
			return &routes[i]
		}
	}
	return nil
}

func matchPath(pattern, path string) bool {
	for {
		pattern, path = strings.TrimPrefix(pattern, "/"), strings.TrimPrefix(path, "/")
		p, prest, pmore := strings.Cut(pattern, "/")
		s, srest, smore := strings.Cut(path, "/")
		if strings.HasPrefix(p, "{") {
			if strings.HasSuffix(p, "...}") {
				return true
			}
			if s == "" {
				return false
			}
		} else if p != s {
			return false
		}
		if !pmore || !smore {
			return pmore == smore
		}
		pattern, path = prest, srest
	}
}
