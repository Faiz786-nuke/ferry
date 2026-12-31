package ops

import (
	"testing"
	"time"

	"ferry/internal/migration"
)

func TestCutoverNeedsTwoPeople(t *testing.T) {
	now := time.Now()
	m := migration.Migration{Phase: migration.Ready}
	if Blocked(ApproveCutover, m, "b", now) == "" {
		t.Fatal("approval without a request")
	}
	rules[RequestCutover].apply(&m, "a")
	if Blocked(ApproveCutover, m, "a", now) == "" {
		t.Fatal("the requester approved their own request")
	}
	if why := Blocked(ApproveCutover, m, "b", now); why != "" {
		t.Fatal(why)
	}
}

func TestEveryActionMakesALegalMove(t *testing.T) {
	now := time.Now()
	for _, p := range migration.Phases {
		for a, r := range rules {
			for _, onNew := range []bool{false, true} {
				m := migration.Migration{Phase: p, RequestedBy: "a", OnNewData: onNew && (p == migration.Observing || p == migration.RollingBack)}
				if a == RequestCutover {
					m.RequestedBy = ""
				}
				if r.ready(m, "b", now) != "" {
					continue
				}
				before := m
				r.apply(&m, "b")
				if m.Phase != before.Phase && !migration.CanMove(before.Phase, m.Phase) {
					t.Errorf("%s in %s makes an illegal move to %s", a, before.Phase, m.Phase)
				}
				if before.OnNewData && m.Phase == migration.RolledBack {
					t.Errorf("%s would drop writes made on the new database", a)
				}
			}
		}
	}
}

func TestFinaliseWaitsForObservation(t *testing.T) {
	now := time.Now()
	m := migration.Migration{Phase: migration.Observing, PhaseSince: now.Add(-time.Hour)}
	m.Spec.Observe = migration.Duration(2 * time.Hour)
	if Blocked(Finalise, m, "a", now) == "" {
		t.Fatal("finalised early")
	}
	if why := Blocked(Finalise, m, "a", now.Add(2*time.Hour)); why != "" {
		t.Fatal(why)
	}
}
