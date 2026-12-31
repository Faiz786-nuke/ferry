package routing

import (
	"fmt"
	"testing"

	"ferry/internal/migration"
	"ferry/internal/perf"
)

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"/orders", "/orders", true}, {"/orders", "/orders/", false}, {"/orders", "/orders/1", false},
		{"/orders/{id}", "/orders/1", true}, {"/orders/{id}", "/orders/", false}, {"/orders/{id}", "/orders/1/items", false},
		{"/files/{p...}", "/files/a/b", true}, {"/orders/{id}/items", "/orders/1/items", true}, {"/", "/", true}, {"/", "/x", false},
	} {
		r := []migration.Route{{Method: "GET", Path: c.pattern}}
		if got := Match(r, "GET", c.path) != nil; got != c.want {
			t.Errorf("%s vs %s: got %v", c.pattern, c.path, got)
		}
		if Match(r, "POST", c.path) != nil {
			t.Error("method ignored")
		}
	}
}

func TestBucketsAreEvenAndOnlyGrow(t *testing.T) {
	counts := make([]int, 100)
	for i := range 100_000 {
		counts[Bucket("m", fmt.Sprint("user-", i))]++
	}
	for b, n := range counts {
		if n < 800 || n > 1200 {
			t.Errorf("bucket %d has %d users, want about 1000", b, n)
		}
	}
}

func TestStays(t *testing.T) {
	c := Config{Routes: []migration.Route{{Method: "GET", Path: "/a/old", StayOnOld: true}, {Method: "GET", Path: "/a/{x}"}}}
	for path, want := range map[string]bool{"/a/old": true, "/a/new": false, "/other": false} {
		if got := c.Stays(Match(c.Routes, "GET", path)); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
	c.UnlistedStayOnOld = true
	if !c.Stays(Match(c.Routes, "GET", "/other")) || !c.Stays(Match(c.Routes, "HEAD", "/a/new")) || c.Stays(Match(c.Routes, "GET", "/a/new")) {
		t.Error("only listed requests may move")
	}
	if !FromMigration(migration.Migration{Spec: migration.Spec{UnlistedStayOnOld: true}}).UnlistedStayOnOld {
		t.Error("the proxy isn't told")
	}
}

func TestConfigFollowsData(t *testing.T) {
	m := migration.Migration{Phase: migration.Observing, OnNewData: true}
	m.Spec.Candidate.URL, m.Spec.Data = "http://a", &migration.DataMove{CandidateURL: "http://b"}
	if c := FromMigration(m); c.CandidateURL != "http://b" || c.Fallback || c.Weight != 100 {
		t.Fatalf("%+v", c)
	}
	m.Phase, m.OnNewData = migration.RolledBack, false
	if c := FromMigration(m); c.Weight != 0 || c.ShadowPercent != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestStagesOfThePerformanceReport(t *testing.T) {
	for phase, want := range map[migration.Phase]perf.Stage{
		migration.Draft: perf.Before, migration.ShadowPhase: perf.Before,
		migration.CanaryPhase: perf.During, migration.Replicating: perf.During, migration.Verifying: perf.During,
		migration.Ready: perf.During, migration.Cutover: perf.During, migration.RollingBack: perf.During,
		migration.Observing: perf.After, migration.Finalised: "", migration.RolledBack: "",
	} {
		if got := FromMigration(migration.Migration{Phase: phase}).Measure; got != want {
			t.Errorf("%s: %q, want %q", phase, got, want)
		}
	}
}
