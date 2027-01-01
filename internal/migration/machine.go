package migration

import (
	"fmt"
	"time"
)

// Phase is where a migration is in its life.
type Phase string

// The phases, in the order a full migration visits them.
const (
	Draft       Phase = "draft"
	ShadowPhase Phase = "shadow"
	CanaryPhase Phase = "canary"
	Replicating Phase = "replicating"
	Verifying   Phase = "verifying"
	Ready       Phase = "ready"
	Cutover     Phase = "cutover"
	Observing   Phase = "observing"
	RollingBack Phase = "rolling_back"
	Finalised   Phase = "finalised"
	RolledBack  Phase = "rolled_back"
)

// Phases lists every phase.
var Phases = []Phase{Draft, ShadowPhase, CanaryPhase, Replicating, Verifying, Ready,
	Cutover, Observing, RollingBack, Finalised, RolledBack}

var next = map[Phase][]Phase{
	Draft:       {ShadowPhase},
	ShadowPhase: {CanaryPhase, RolledBack},
	CanaryPhase: {Replicating, Observing, RolledBack},
	Replicating: {Verifying, RolledBack},
	Verifying:   {Ready, RolledBack},
	Ready:       {Cutover, Verifying, RolledBack},
	Cutover:     {Observing, Ready, RolledBack},
	Observing:   {Finalised, RolledBack, RollingBack},
	RollingBack: {RolledBack},
}

// CanMove reports whether a phase change is legal.
func CanMove(from, to Phase) bool {
	for _, p := range next[from] {
		if p == to {
			return true
		}
	}
	return false
}

// Terminal reports whether nothing more can happen.
func (p Phase) Terminal() bool { return p == Finalised || p == RolledBack }

// Hold asks every proxy to pause requests until the switch commits or it expires.
type Hold struct {
	ID    string   `json:"id"`
	Limit Duration `json:"limit"`
	// CommitBy is when the switch can no longer happen, by the control
	// database's clock. It is earlier than any proxy's limit, which leaves time
	// to make the old side writable again before requests are let go.
	CommitBy time.Time `json:"commit_by"`
	// Turn orders this switch among everything else that changes a write block.
	Turn int64 `json:"turn"`
}

// CommitWithin is the part of a hold in which the switch has to finish.
func CommitWithin(limit time.Duration) time.Duration { return limit * 3 / 4 }

// Migration is the persisted state.
type Migration struct {
	ID         string    `json:"id"`
	ProjectID  string    `json:"project_id"`
	Name       string    `json:"name"`
	Spec       Spec      `json:"spec"`
	Phase      Phase     `json:"phase"`
	Step       int       `json:"canary_step"`
	Version    int64     `json:"version"`
	PhaseSince time.Time `json:"phase_since"`
	// StepVersion is the version at which the current step began. Results
	// measured under an older version don't count towards it.
	StepVersion int64 `json:"step_version"`
	// OnNewData is true from the moment traffic uses the new database.
	OnNewData bool `json:"on_new_data"`
	// Baseline is how the old service did in the steps before this one.
	Baseline Count `json:"baseline"`
	// BaselineP95 is the slowest p95 that the old service had at the end of a
	// step. Zero if it never had enough requests.
	BaselineP95 time.Duration `json:"baseline_p95_ns,omitempty"`
	Paused      bool          `json:"paused"`
	// RollbackAsked is set when a rollback must wait for a running cutover.
	RollbackAsked bool      `json:"rollback_asked"`
	RequestedBy   string    `json:"requested_by,omitempty"`
	ApprovedBy    string    `json:"approved_by,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	Hold          *Hold     `json:"hold,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Weight is the share of users sent to the new service.
func (m Migration) Weight() int {
	switch m.Phase {
	case CanaryPhase:
		if m.Step >= 0 && m.Step < len(m.Spec.Canary.Steps) {
			return m.Spec.Canary.Steps[m.Step]
		}
		return 0
	case Replicating, Verifying, Ready, Cutover, Observing, RollingBack, Finalised:
		return 100
	default:
		return 0
	}
}

// Advance applies a decision. What the step showed about the old service is
// kept, because later steps may no longer use it.
func (m *Migration) Advance(d Decision, o Observation) {
	m.Phase, m.Step, m.Reason = d.To, d.Step, d.Reason
	m.Baseline = m.Baseline.Plus(o.StepLegacy)
	if o.Legacy.Requests >= m.Spec.Health.MinRequests {
		m.BaselineP95 = max(m.BaselineP95, o.Legacy.P95)
	}
}

// Side holds the recent results for one service.
type Side struct {
	Requests int64         `json:"requests"`
	Errors   int64         `json:"errors"`
	P95      time.Duration `json:"p95_ns"`
}

// ErrorRatio is zero when there were no requests.
func (s Side) ErrorRatio() float64 { return Count{s.Requests, s.Errors}.Ratio() }

// Slot holds the results of one stretch of time.
type Slot struct {
	Old Count `json:"old"`
	New Count `json:"new"`
}

// Observation is everything the rules may look at.
type Observation struct {
	// Proxies counts proxies that reported recently with the current config.
	Proxies int `json:"proxies"`
	// StaleProxies counts registered proxies that went quiet or lag behind.
	StaleProxies int  `json:"stale_proxies"`
	BreakerOpen  bool `json:"breaker_open"`
	// BreakerRun is what made proxies stop using the new service.
	BreakerRun Count `json:"breaker_run"`
	// Legacy and Candidate cover the health window.
	Legacy    Side `json:"legacy"`
	Candidate Side `json:"candidate"`
	// SteadyP95 is the lowest p95 of the new service in the last SteadyWindows
	// health windows. Zero until each of them has enough requests. It is only
	// measured when the old service has too few requests to compare with.
	SteadyP95 time.Duration `json:"steady_p95_ns,omitempty"`
	// Recent splits the last hour of the current step, oldest first.
	Recent []Slot `json:"recent,omitempty"`
	// The remaining counters cover the time since the current step began.
	StepRequests int64 `json:"step_requests"`
	StepLegacy   Count `json:"step_legacy"`
	Compared     int64 `json:"compared"`
	Mismatched   int64 `json:"mismatched"`
	// Data results are nil until they are known.
	Data *DataObservation `json:"data,omitempty"`
}

// DataObservation describes the database move.
type DataObservation struct {
	PreflightOK bool  `json:"preflight_ok"`
	CopyDone    bool  `json:"copy_done"`
	LagBytes    int64 `json:"lag_bytes"`
	Verified    bool  `json:"verified"`
	Differences int64 `json:"differences"`
}

// Decision is what should happen now. An empty To means stay.
type Decision struct {
	To     Phase  `json:"to,omitempty"`
	Step   int    `json:"step,omitempty"`
	Reason string `json:"reason"`
}

// Decide applies the rules. Unknown or missing data never moves a migration forward.
func Decide(m Migration, o Observation, now time.Time) Decision {
	if m.Phase == Draft || m.Phase == Cutover || m.Phase == RollingBack || m.Phase.Terminal() {
		return Decision{Reason: "no automatic action in this phase"}
	}
	if why := unhealthy(m, o); why != "" {
		if m.OnNewData {
			return Decision{To: RollingBack, Reason: why}
		}
		return Decision{To: RolledBack, Reason: why}
	}
	if m.Paused {
		return Decision{Reason: "paused by an operator"}
	}
	if o.Proxies < m.Spec.MinProxies {
		return Decision{Reason: fmt.Sprintf("waiting for proxies: %d of %d reporting", o.Proxies, m.Spec.MinProxies)}
	}
	if o.StaleProxies > 0 {
		return Decision{Reason: fmt.Sprintf("waiting for proxies that are quiet or out of date: %d", o.StaleProxies)}
	}
	if m.Weight() > 0 {
		if e := m.Evidence(o); e.Suspicious() {
			r := e.Worst().Run
			return Decision{Reason: fmt.Sprintf("waiting: %d of %d requests to the new service failed, which could be chance", r.Errors, r.Requests)}
		}
	}
	age := now.Sub(m.PhaseSince)
	switch m.Phase {
	case ShadowPhase:
		sh := m.Spec.Shadow
		if o.Compared < sh.MinCompared {
			return Decision{Reason: fmt.Sprintf("compared %d of %d responses", o.Compared, sh.MinCompared)}
		}
		if r := float64(o.Mismatched) / float64(o.Compared); r > sh.MaxMismatchRatio {
			return Decision{Reason: fmt.Sprintf("blocked: %.2f%% of responses differ, limit is %.2f%%", r*100, sh.MaxMismatchRatio*100)}
		}
		if age < sh.MinDuration.D() {
			return Decision{Reason: "waiting for the minimum comparison time"}
		}
		if m.Spec.Data != nil && (o.Data == nil || !o.Data.PreflightOK) {
			return Decision{Reason: "blocked: database checks have not passed"}
		}
		return Decision{To: CanaryPhase, Reason: "responses match"}
	case CanaryPhase:
		c := m.Spec.Canary
		if age < c.StepMinTime.D() {
			return Decision{Reason: "waiting for the minimum step time"}
		}
		if o.StepRequests < c.StepMinReqs {
			return Decision{Reason: fmt.Sprintf("new service handled %d of %d requests", o.StepRequests, c.StepMinReqs)}
		}
		if m.Step < len(c.Steps)-1 {
			return Decision{To: CanaryPhase, Step: m.Step + 1, Reason: fmt.Sprintf("healthy at %d%%", m.Weight())}
		}
		if m.Spec.Data != nil {
			return Decision{To: Replicating, Reason: "new service handles all traffic"}
		}
		return Decision{To: Observing, Reason: "new service handles all traffic"}
	case Replicating:
		if o.Data == nil || !o.Data.CopyDone {
			return Decision{Reason: "copying existing rows"}
		}
		if o.Data.LagBytes > m.Spec.Data.MaxLagBytes {
			return Decision{Reason: "waiting for replication to catch up"}
		}
		return Decision{To: Verifying, Reason: "copy finished"}
	case Verifying:
		if o.Data == nil || !o.Data.Verified {
			return Decision{Reason: "comparing every row"}
		}
		if o.Data.Differences > 0 {
			return Decision{Reason: fmt.Sprintf("blocked: %d rows differ", o.Data.Differences)}
		}
		return Decision{To: Ready, Reason: "all rows match"}
	case Ready:
		return Decision{Reason: "waiting for approval"}
	default:
		return Decision{Reason: "waiting for a person to finalise"}
	}
}

// Evidence judges the recent results of the new service.
func (m Migration) Evidence(o Observation) (e Evidence) {
	h := m.Spec.Health
	normal := ExpectedErrors(m.Baseline.Plus(o.StepLegacy), h.MaxErrorRatio)
	for _, s := range o.Recent {
		expected := normal
		// Failures that the old service has at the same time aren't the new one's fault.
		if s.Old.Requests >= h.MinRequests {
			expected = max(expected, s.Old.Ratio())
		}
		e.Add(s.New, expected, h.MaxErrorRatio)
	}
	return e
}

// SteadyWindows is for how many health windows in a row the new service must be
// slow before it counts, once nobody uses the old service. Without the old
// service next to it, a short slowdown could have a cause that both share.
const SteadyWindows = 3

func unhealthy(m Migration, o Observation) string {
	if m.Weight() == 0 {
		return ""
	}
	if o.BreakerOpen {
		why := "a proxy stopped using the new service after repeated errors"
		if r := o.BreakerRun; r.Errors > 0 {
			why += fmt.Sprintf(": %d of %d requests failed", r.Errors, r.Requests)
		}
		return why
	}
	h := m.Spec.Health
	if e := m.Evidence(o); e.Strong() {
		r := e.Worst().Run
		why := fmt.Sprintf("%d of %d requests to the new service failed (%.2f%%)", r.Errors, r.Requests, r.Ratio()*100)
		if old := m.Baseline.Plus(o.StepLegacy); old.Requests > 0 {
			why += fmt.Sprintf(", the old one's normal is %.2f%%", old.Ratio()*100)
		}
		return why
	}
	slower := func(now, before time.Duration) bool {
		return before > 0 && now > h.LatencyFloor.D() && float64(now) > float64(before)*h.MaxLatencyRatio
	}
	if o.Legacy.Requests < h.MinRequests {
		if slower(o.SteadyP95, m.BaselineP95) {
			return fmt.Sprintf("p95 latency stayed at %s or more, which is more than %.1f times the %s that the old service had",
				o.SteadyP95.Round(time.Millisecond), h.MaxLatencyRatio, m.BaselineP95.Round(time.Millisecond))
		}
		return ""
	}
	if o.Candidate.Requests >= h.MinRequests && slower(o.Candidate.P95, o.Legacy.P95) {
		return fmt.Sprintf("p95 latency %s is more than %.1f times the old service's %s",
			o.Candidate.P95.Round(time.Millisecond), h.MaxLatencyRatio, o.Legacy.P95.Round(time.Millisecond))
	}
	return ""
}
