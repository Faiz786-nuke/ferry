package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"ferry/internal/auth"
	"ferry/internal/migration"
	"ferry/internal/testpg"
)

var ctx = context.Background()

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(ctx, testpg.Old.Create(t).DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

func seed(t *testing.T, s *Store) migration.Migration {
	t.Helper()
	p, err := s.CreateProject(ctx, "demo", "Admin@example.com", "test")
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.CreateMigration(ctx, p.ID, "orders", migration.Spec{MinProxies: 1}.WithDefaults(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func start(m *migration.Migration) error { m.Phase = migration.ShadowPhase; return nil }

func TestMigrateIsRepeatableConcurrentAndReversible(t *testing.T) {
	t.Parallel()
	s, err := Open(ctx, testpg.Old.Create(t).DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := s.Migrate(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err := s.MigrateTo(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
}

// A database that is in use is upgraded, and a release rollback keeps working.
func TestUpgradeKeepsData(t *testing.T) {
	t.Parallel()
	s, err := Open(ctx, testpg.Old.Create(t).DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.MigrateTo(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// Written the way the first version does.
	var id string
	spec := migration.Spec{MinProxies: 1}.WithDefaults()
	if err := s.db.QueryRow(ctx, `WITH p AS (INSERT INTO projects (name) VALUES ('demo') RETURNING id)
		INSERT INTO migrations (project_id, name, spec, phase, version, step_version) SELECT id, 'orders', $1, 'canary', 7, 7 FROM p RETURNING id::text`, spec).Scan(&id); err != nil {
		t.Fatal(err)
	}
	const v1Report = `INSERT INTO proxies (id, migration_id, config_version, hold_id, hold_state, breaker_open) VALUES ($2,$1,7,'','',true)
		ON CONFLICT (migration_id, id) DO UPDATE SET last_seen=now()`
	if _, err := s.db.Exec(ctx, v1Report, id, "p1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	m, err := s.MigrationByID(ctx, id)
	if err != nil || m.Phase != migration.CanaryPhase || m.Baseline.Requests != 0 {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := s.db.Exec(ctx, v1Report, id, "p2"); err != nil {
		t.Fatalf("the first version can't report after the upgrade: %v", err)
	}
	if o, err := s.Observe(ctx, m); err != nil || !o.BreakerOpen || o.Proxies != 2 {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := s.Mutate(ctx, Change{ID: id, Actor: "a", Action: "x", Apply: func(m *migration.Migration) error { m.Baseline.Requests = 5; return nil }}); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateTo(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := s.db.QueryRow(ctx, `SELECT version FROM migrations WHERE id=$1`, id).Scan(&version); err != nil || version != 8 {
		t.Fatalf("version %d, %v", version, err)
	}
}

func TestMoments(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	now := time.Now().UTC().Truncate(time.Microsecond)
	stay := migration.Moment{At: now, State: m.State(), Decision: migration.Decision{Reason: "waiting"},
		Observation: migration.Observation{Recent: []migration.Slot{{Old: migration.Count{Requests: 9, Errors: 1}}}}}
	if err := s.SaveMoment(ctx, m.ID, stay); err != nil {
		t.Fatal(err)
	}
	moved := migration.Moment{At: now.Add(time.Second), State: m.State(), Decision: migration.Decision{To: migration.ShadowPhase, Reason: "go"}}
	for _, apply := range []func(*migration.Migration) error{func(*migration.Migration) error { return errors.New("no") }, start} {
		_, _ = s.Mutate(ctx, Change{ID: m.ID, Actor: "a", Action: "x", Guard: MomentGuard(m.ID, moved), Apply: apply})
	}
	got, err := s.Moments(ctx, m.ID)
	if err != nil || len(got) != 2 { // the failed change left nothing behind
		t.Fatalf("%d moments, %v", len(got), err)
	}
	if !got[0].At.Equal(now) || got[0].Observation.Recent[0].Old.Errors != 1 || got[1].Decision != moved.Decision {
		t.Fatalf("got %+v", got)
	}
	if _, err := s.db.Exec(ctx, `UPDATE migrations SET phase='rolled_back', updated_at=now() - interval '91 days'`); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneSamples(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Moments(ctx, m.ID); len(got) != 0 {
		t.Fatalf("%d old moments were kept", len(got))
	}
}

func TestMutateRejectsStaleVersion(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	var wg sync.WaitGroup
	results := make(chan error, 10)
	for range 10 {
		wg.Go(func() {
			_, err := s.Mutate(ctx, Change{ID: m.ID, Version: m.Version, Actor: "a", Action: "start", Apply: start})
			results <- err
		})
	}
	wg.Wait()
	close(results)
	won := 0
	for err := range results {
		if err == nil {
			won++
		} else if !errors.Is(err, ErrConflict) {
			t.Error(err)
		}
	}
	if won != 1 {
		t.Fatalf("%d concurrent updates succeeded, want 1", won)
	}
	ev, err := s.Events(ctx, m.ProjectID, m.ID, 0, 50)
	if err != nil || len(ev) != 2 {
		t.Fatalf("want created and one start in the audit log, got %d, %v", len(ev), err)
	}
}

func TestMutateRollsBackEverythingOnError(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	for name, apply := range map[string]func(*migration.Migration) error{
		"error":   func(m *migration.Migration) error { m.Paused = true; return errors.New("no") },
		"illegal": func(m *migration.Migration) error { m.Phase = migration.Finalised; return nil },
	} {
		if _, err := s.Mutate(ctx, Change{ID: m.ID, Actor: "a", Action: "x", Apply: apply}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	got, _ := s.MigrationByID(ctx, m.ID)
	ev, _ := s.Events(ctx, m.ProjectID, m.ID, 0, 50)
	if got.Version != 1 || got.Paused || len(ev) != 1 {
		t.Fatalf("partial change was saved: %+v, %d events", got, len(ev))
	}
}

func TestAuditIsAppendOnly(t *testing.T) {
	t.Parallel()
	s := open(t)
	seed(t, s)
	for _, q := range []string{"DELETE FROM audit_events", "UPDATE audit_events SET actor='x'", "TRUNCATE audit_events"} {
		if _, err := s.db.Exec(ctx, q); err == nil {
			t.Errorf("%s was allowed", q)
		}
	}
}

func TestLeaseTakeoverBlocksOldOwner(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	a, err := s.AcquireLease(ctx, m.ID, "a", 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcquireLease(ctx, m.ID, "b", time.Minute); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("second owner allowed: %v", err)
	}
	if again, err := s.AcquireLease(ctx, m.ID, "a", 300*time.Millisecond); err != nil || again.Epoch != a.Epoch {
		t.Fatal("renewing must keep the epoch", err)
	}
	time.Sleep(400 * time.Millisecond)
	if _, err := s.AcquireLease(ctx, m.ID, "b", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mutate(ctx, Change{ID: m.ID, Actor: "a", Action: "x", Lease: a, Apply: start}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("a worker that lost its lease changed state: %v", err)
	}
}

func hist(bucket int, n int64) []int64 {
	h := make([]int64, len(Buckets)+1)
	h[bucket] = n
	return h
}

func TestObserveAndDuplicateReports(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	r := Report{ProxyID: "p1", Seq: 1, ConfigVersion: m.Version, Compared: 7, Mismatched: 2,
		Legacy:    SideCounts{100, 1, hist(3, 100)},
		Candidate: SideCounts{50, 5, hist(6, 50)}}
	for range 3 {
		if err := s.SaveReport(ctx, m.ID, r); err != nil {
			t.Fatal(err)
		}
	}
	o, err := s.Observe(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if o.Proxies != 1 || o.Legacy.Requests != 100 || o.Candidate.Errors != 5 || o.Compared != 7 || o.Mismatched != 2 ||
		o.Candidate.P95 != 50*time.Millisecond || o.Data != nil || o.StepLegacy != (migration.Count{Requests: 100, Errors: 1}) ||
		len(o.Recent) != 1 || o.Recent[0] != (migration.Slot{Old: migration.Count{Requests: 100, Errors: 1}, New: migration.Count{Requests: 50, Errors: 5}}) {
		t.Fatalf("got %+v", o)
	}
}

// Slowness counts without the old service only if it lasts for three windows.
func TestSteadySlowness(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	m, err := s.Mutate(ctx, Change{ID: m.ID, Actor: "a", Action: "x", Apply: func(m *migration.Migration) error {
		m.BaselineP95 = 20 * time.Millisecond
		return start(m)
	}})
	if err != nil || m.BaselineP95 != 20*time.Millisecond {
		t.Fatalf("%+v %v", m, err)
	}
	seq := int64(0)
	save := func(ago time.Duration, version, n int64, bucket int) {
		t.Helper()
		seq++
		if err := s.SaveReport(ctx, m.ID, Report{ProxyID: "p", Seq: seq, ConfigVersion: version, Legacy: SideCounts{Hist: []int64{}}, Candidate: SideCounts{n, 0, hist(bucket, n)}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(ctx, `UPDATE samples SET at = now() - $3::interval WHERE migration_id=$1 AND seq=$2`, m.ID, seq, ago); err != nil {
			t.Fatal(err)
		}
	}
	want := func(d time.Duration) {
		t.Helper()
		if o, err := s.Observe(ctx, m); err != nil || o.SteadyP95 != d {
			t.Fatalf("got %s, %v, want %s", o.SteadyP95, err, d)
		}
	}
	w := m.Spec.Health.Window.D()
	want(0)
	save(w/2, m.Version, 100, 11)
	save(w+w/2, m.Version, 100, 10)
	save(2*w+w/2, m.Version-1, 100, 11) // measured in an earlier step
	want(0)
	save(2*w+w/2, m.Version, 5, 11) // too few
	want(0)
	save(2*w+w/2, m.Version, 15, 11)
	want(250 * time.Millisecond) // the best of the three
	save(3*w+w/2, m.Version, 100, 0)
	want(250 * time.Millisecond)
	save(w+w/2, m.Version, 9000, 2)
	want(5 * time.Millisecond)
}

func TestTraffic(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	for i, ago := range []int{3, 13, 13, 500} { // slots of 5 seconds: this or the last one, one with two reports, too old
		id := fmt.Sprintf("p%d", i)
		if err := s.SaveReport(ctx, m.ID, Report{ProxyID: id, Seq: 1, Legacy: SideCounts{100, 2, hist(3, 100)}, Candidate: SideCounts{10, 1, hist(6, 10)}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(ctx, `UPDATE samples SET at = to_timestamp(floor(extract(epoch FROM now()) / 5) * 5 + 1 - $3::int) WHERE migration_id=$1 AND proxy_id=$2`, m.ID, id, ago); err != nil {
			t.Fatal(err)
		}
	}
	ps, err := s.Traffic(ctx, m.ID, 5*time.Second, 60)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 || !ps[0].At.Before(ps[1].At) || ps[0].Legacy.Requests != 200 || ps[0].Legacy.Errors != 4 ||
		ps[0].Candidate.P95 != 50*time.Millisecond || ps[1].Legacy.Requests != 100 {
		t.Fatalf("got %+v", ps)
	}
}

func TestHoldNeedsEveryProxy(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	report := func(id, state string) {
		t.Helper()
		if err := s.SaveReport(ctx, m.ID, Report{ProxyID: id, Seq: time.Now().UnixNano(), HoldID: "h", HoldState: state,
			Legacy: SideCounts{Hist: []int64{}}, Candidate: SideCounts{Hist: []int64{}}}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool, wantErr error) {
		t.Helper()
		if ok, err := s.HoldReady(ctx, m.ID, "h", 1); ok != want || !errors.Is(err, wantErr) {
			t.Fatalf("got %v, %v", ok, err)
		}
	}
	check(false, nil) // no proxies at all
	report("a", "drained")
	report("b", "draining")
	check(false, nil)
	report("b", "drained")
	check(true, nil)
	report("a", "expired")
	check(false, ErrHoldBroken)
}

func TestTokensAndSessions(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	secret, tok, err := s.CreateToken(ctx, m.ProjectID, "ci", auth.Operator, time.Hour, "a@example.com", "test")
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.PrincipalByToken(ctx, secret)
	if err != nil || p.TokenRole != auth.Operator || p.Person != "a@example.com" {
		t.Fatalf("%+v %v", p, err)
	}
	if r, _ := s.RoleIn(ctx, p, "00000000-0000-0000-0000-000000000000"); r != auth.None {
		t.Fatal("token works in another project")
	}
	if err := s.RevokeToken(ctx, m.ProjectID, tok.ID, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrincipalByToken(ctx, secret); !errors.Is(err, ErrNotFound) {
		t.Fatal("revoked token works")
	}
	old, _, _ := s.CreateToken(ctx, m.ProjectID, "old", auth.Viewer, -time.Second, "a", "test")
	if _, err := s.PrincipalByToken(ctx, old); !errors.Is(err, ErrNotFound) {
		t.Fatal("expired token works")
	}
	sess, err := s.CreateSession(ctx, "iss", "sub", "Admin@Example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	p, err = s.PrincipalBySession(ctx, sess)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := s.RoleIn(ctx, p, m.ProjectID); r != auth.Admin {
		t.Fatalf("role %q", r)
	}
	if err := s.SetMember(ctx, m.ProjectID, "admin@example.com", auth.Viewer, "test"); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("last admin removed: %v", err)
	}
	_ = s.DeleteSession(ctx, sess)
	if _, err := s.PrincipalBySession(ctx, sess); !errors.Is(err, ErrNotFound) {
		t.Fatal("signed-out session works")
	}
}

func TestSwitchCannotCommitLate(t *testing.T) {
	t.Parallel()
	s := open(t)
	m := seed(t, s)
	if err := s.SaveReport(ctx, m.ID, Report{ProxyID: "a", Seq: 1, HoldID: "h", HoldState: "drained",
		Legacy: SideCounts{Hist: []int64{}}, Candidate: SideCounts{Hist: []int64{}}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		left   time.Duration
		commit error
		missed int
	}{{time.Minute, nil, 0}, {-time.Millisecond, ErrHoldTooLate, 1}} {
		var now time.Time // deadlines use the database's clock, not this machine's
		if err := s.db.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Mutate(ctx, Change{ID: m.ID, Apply: func(m *migration.Migration) error {
			m.Hold = &migration.Hold{ID: "h", CommitBy: now.Add(c.left)}
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
		ms, err := s.MissedSwitches(ctx)
		if err != nil || len(ms) != c.missed {
			t.Fatalf("missed switches: %d, %v", len(ms), err)
		}
		_, err = s.Mutate(ctx, Change{ID: m.ID, Guard: HoldGuard(m.ID, "h", 1), Apply: func(*migration.Migration) error { return nil }})
		if !errors.Is(err, c.commit) {
			t.Fatalf("with %s left: %v", c.left, err)
		}
	}
}
