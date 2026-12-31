// Package ops holds the actions people can take on a migration. The API and the
// dashboard share it, so both follow the same rules.
package ops

import (
	"context"
	"fmt"
	"time"

	"ferry/internal/auth"
	"ferry/internal/migration"
	"ferry/internal/store"
)

// Action is something a person asks for.
type Action string

// Actions.
const (
	Start          Action = "start"
	Pause          Action = "pause"
	Resume         Action = "resume"
	Restart        Action = "restart_step"
	RequestCutover Action = "request_cutover"
	ApproveCutover Action = "approve_cutover"
	Rollback       Action = "rollback"
	Finalise       Action = "finalise"
)

type rule struct {
	perm  auth.Permission
	ready func(m migration.Migration, person string, now time.Time) string
	apply func(m *migration.Migration, person string)
}

func in(m migration.Migration, ps ...migration.Phase) bool {
	for _, p := range ps {
		if m.Phase == p {
			return true
		}
	}
	return false
}

func only(ps ...migration.Phase) func(migration.Migration, string, time.Time) string {
	return func(m migration.Migration, _ string, _ time.Time) string {
		if !in(m, ps...) {
			return fmt.Sprintf("not possible while the migration is in %s", m.Phase)
		}
		return ""
	}
}

var running = []migration.Phase{migration.ShadowPhase, migration.CanaryPhase, migration.Replicating, migration.Verifying, migration.Ready}

var rules = map[Action]rule{
	Start: {auth.Operate, only(migration.Draft), func(m *migration.Migration, _ string) { m.Phase = migration.ShadowPhase }},
	Pause: {auth.Operate, func(m migration.Migration, _ string, _ time.Time) string {
		if m.Paused || !in(m, running...) {
			return "nothing to pause"
		}
		return ""
	}, func(m *migration.Migration, _ string) { m.Paused = true }},
	Resume: {auth.Operate, func(m migration.Migration, _ string, _ time.Time) string {
		if !m.Paused {
			return "not paused"
		}
		return ""
	}, func(m *migration.Migration, _ string) { m.Paused = false }},
	// Restarting drops the counters, for example after fixing a mismatch.
	Restart: {auth.Operate, only(migration.ShadowPhase, migration.CanaryPhase), func(m *migration.Migration, _ string) { m.PhaseSince = time.Time{} }},
	RequestCutover: {auth.Operate, func(m migration.Migration, _ string, _ time.Time) string {
		switch {
		case !in(m, migration.Ready):
			return "the data is not ready yet"
		case m.RequestedBy != "":
			return "already requested by " + m.RequestedBy
		}
		return ""
	}, func(m *migration.Migration, p string) { m.RequestedBy = p }},
	ApproveCutover: {auth.Approve, func(m migration.Migration, p string, _ time.Time) string {
		switch {
		case !in(m, migration.Ready) || m.RequestedBy == "":
			return "nobody has requested a cutover"
		case m.Paused:
			return "the migration is paused"
		case m.RequestedBy == p:
			return "someone other than the requester must approve"
		}
		return ""
	}, func(m *migration.Migration, p string) { m.ApprovedBy, m.Phase = p, migration.Cutover }},
	Rollback: {auth.Operate, only(append(append([]migration.Phase{}, running...), migration.Cutover, migration.Observing)...),
		func(m *migration.Migration, _ string) {
			switch {
			case m.Phase == migration.Cutover:
				m.RollbackAsked = true // the worker finishes or undoes the switch first
			case m.OnNewData:
				m.Phase = migration.RollingBack
			default:
				m.Phase = migration.RolledBack
			}
		}},
	Finalise: {auth.Approve, func(m migration.Migration, _ string, now time.Time) string {
		if !in(m, migration.Observing) {
			return "only possible after the move is complete"
		}
		if left := m.Spec.Observe.D() - now.Sub(m.PhaseSince); left > 0 {
			return fmt.Sprintf("the observation period ends in %s", left.Round(time.Second))
		}
		return ""
	}, func(m *migration.Migration, _ string) { m.Phase = migration.Finalised }},
}

// Order is how actions are listed for people.
var Order = []Action{Start, RequestCutover, ApproveCutover, Finalise, Resume, Pause, Restart, Rollback}

// Permission returns what an action needs, and false for unknown actions.
func Permission(a Action) (auth.Permission, bool) { r, ok := rules[a]; return r.perm, ok }

// Blocked explains why an action can't be taken now, or returns "".
func Blocked(a Action, m migration.Migration, person string, now time.Time) string {
	return rules[a].ready(m, person, now)
}

// Refused is returned when an action isn't possible now. Its text is for users.
type Refused struct{ Why string }

func (e *Refused) Error() string { return e.Why }

// Do performs an action. The caller must have checked the permission.
func Do(ctx context.Context, s *store.Store, id string, version int64, a Action, p auth.Principal, reason string) (migration.Migration, error) {
	r, ok := rules[a]
	if !ok {
		return migration.Migration{}, &Refused{"unknown action"}
	}
	return s.Mutate(ctx, store.Change{ID: id, Version: version, Actor: p.Label, Action: "user." + string(a),
		Detail: map[string]string{"note": reason},
		Apply: func(m *migration.Migration) error {
			if why := r.ready(*m, p.Person, time.Now()); why != "" {
				return &Refused{why}
			}
			r.apply(m, p.Person)
			m.Reason = "requested by " + p.Label
			if reason != "" {
				m.Reason += ": " + reason
			}
			return nil
		}})
}
