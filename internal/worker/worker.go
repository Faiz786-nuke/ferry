// Package worker moves migrations forward. Any number of workers can run; a
// lease makes sure that only one acts on a migration at a time.
package worker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"ferry/internal/cutover"
	"ferry/internal/httpx"
	"ferry/internal/migration"
	"ferry/internal/pgmove"
	"ferry/internal/secrets"
	"ferry/internal/store"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	// leaseTTL is longer than any hold, so a new owner can't start until the
	// old one's switch has certainly ended.
	leaseTTL   = 10 * time.Second
	leaseRenew = 2 * time.Second
	stepEvery  = 500 * time.Millisecond
	// rescueEvery must be well below the part of a hold kept for cleaning up.
	rescueEvery = 100 * time.Millisecond
	actor       = "ferry-worker"
	// verifyMaxAge is how old a row check may be when a switch starts.
	verifyMaxAge = time.Hour
	// Starting replication waits for transactions that are open on the database
	// server, which may take long. Nothing else happens meanwhile, not even a
	// rollback, so Ferry gives up after a while and tries again.
	copyStart    = 2 * time.Minute
	reverseStart = 20 * time.Second
)

var tracer = otel.Tracer("ferry/worker")

// Worker runs migrations.
type Worker struct {
	Store   *store.Store
	Secrets secrets.Resolver
	Log     *slog.Logger
	ID      string

	mu      sync.Mutex
	running map[string]bool
	phase   *prometheus.GaugeVec
	lag     *prometheus.GaugeVec
	diffs   *prometheus.GaugeVec
	errs    *prometheus.CounterVec
	hold    prometheus.Histogram
	beat    prometheus.Gauge
}

// New builds a worker.
func New(s *store.Store, sec secrets.Resolver, log *slog.Logger, id string, reg prometheus.Registerer) *Worker {
	w := &Worker{Store: s, Secrets: sec, Log: log, ID: id, running: map[string]bool{},
		phase: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "ferry_migration_phase", Help: "1 for the current phase."}, []string{"migration", "name", "phase"}),
		lag:   prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "ferry_replication_lag_bytes", Help: "Changes not copied yet."}, []string{"migration"}),
		diffs: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "ferry_row_differences", Help: "Rows that differ after the last check."}, []string{"migration"}),
		errs:  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "ferry_worker_errors_total", Help: "Failed attempts to move a migration forward."}, []string{"migration"}),
		hold: prometheus.NewHistogram(prometheus.HistogramOpts{Name: "ferry_switch_seconds", Help: "Duration of successful database switches.",
			Buckets: []float64{.1, .25, .5, .75, 1, 1.5, 2, 3}}),
		beat: prometheus.NewGauge(prometheus.GaugeOpts{Name: "ferry_worker_last_loop_timestamp_seconds", Help: "When the worker last looked for work."}),
	}
	if reg != nil {
		reg.MustRegister(w.phase, w.lag, w.diffs, w.errs, w.hold, w.beat)
	}
	return w
}

// Run looks for work until the context ends, then waits for it to stop safely.
func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { w.rescue(ctx) })
	prune := time.Now()
	for {
		ms, err := w.Store.ActiveMigrations(ctx)
		if err != nil && ctx.Err() == nil {
			w.Log.ErrorContext(ctx, "can't list migrations", "err", err)
		}
		if err == nil {
			w.beat.SetToCurrentTime()
		}
		for _, m := range ms {
			w.mu.Lock()
			busy := w.running[m.ID]
			w.running[m.ID] = true
			w.mu.Unlock()
			if busy {
				continue
			}
			wg.Go(func() {
				defer func() { w.mu.Lock(); delete(w.running, m.ID); w.mu.Unlock() }()
				w.own(ctx, m.ID)
			})
		}
		if time.Since(prune) > time.Minute {
			prune = time.Now()
			if err := w.Store.PruneSamples(ctx); err != nil && ctx.Err() == nil {
				w.Log.WarnContext(ctx, "can't remove old samples", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// own takes the lease and works until it is lost or the migration is over.
func (w *Worker) own(ctx context.Context, id string) {
	lease, err := w.Store.AcquireLease(ctx, id, w.ID, leaseTTL)
	if err != nil {
		if !errors.Is(err, store.ErrLeaseLost) && ctx.Err() == nil {
			w.Log.ErrorContext(ctx, "can't take the lease", "migration", id, "err", err)
		}
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	j := &job{w: w, id: id, lease: lease, log: w.Log.With("migration", id), backoff: stepEvery}
	defer func() {
		cancel()
		j.wg.Wait()
		if j.mover != nil {
			j.mover.Close()
		}
		rctx, done := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer done()
		_ = w.Store.ReleaseLease(rctx, lease)
		w.phase.DeletePartialMatch(prometheus.Labels{"migration": id})
	}()
	go func() { // renewing must not wait for a slow step
		last := time.Now()
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(leaseRenew):
			}
			rctx, done := context.WithTimeout(ctx, leaseRenew)
			l, err := w.Store.AcquireLease(rctx, id, w.ID, leaseTTL)
			done()
			if err == nil && l.Epoch == lease.Epoch {
				last = time.Now()
			} else if errors.Is(err, store.ErrLeaseLost) || err == nil || time.Since(last) > leaseTTL-leaseRenew {
				cancel()
			}
		}
	}()
	for ctx.Err() == nil {
		ctx := httpx.WithNewID(ctx) // ties the log lines of a step to what it changed
		more, err := j.step(ctx)
		switch {
		case errors.Is(err, store.ErrLeaseLost):
			return
		case errors.Is(err, store.ErrConflict): // a person changed it first
		case err != nil && ctx.Err() == nil:
			w.errs.WithLabelValues(id).Inc()
			j.log.ErrorContext(ctx, "step failed", "err", err, "retry_in", j.backoff.String())
			j.backoff = min(j.backoff*2, time.Minute)
		case err == nil:
			j.backoff = stepEvery
		}
		if !more {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(j.backoff):
		}
	}
}

// job is one worker's ownership of one migration.
type job struct {
	w       *Worker
	id      string
	lease   *store.Lease
	log     *slog.Logger
	mover   *pgmove.Mover
	backoff time.Duration
	wg      sync.WaitGroup

	checkedAt time.Time
	saved     time.Time // when a decision to stay was last recorded
	mu        sync.Mutex
	verifying bool
	verifyErr error
	verified  *store.DataStatus
}

func (j *job) change(ctx context.Context, m migration.Migration, action string, apply func(*migration.Migration) error) (migration.Migration, error) {
	return j.w.Store.Mutate(ctx, store.Change{ID: j.id, Version: m.Version, Actor: actor, Action: action, Lease: j.lease, Apply: apply})
}

// step looks once and does at most one thing. It returns false when done.
func (j *job) step(ctx context.Context) (more bool, err error) {
	m, err := j.w.Store.MigrationByID(ctx, j.id)
	if err != nil {
		return true, err
	}
	j.w.phase.DeletePartialMatch(prometheus.Labels{"migration": j.id})
	j.w.phase.WithLabelValues(j.id, m.Name, string(m.Phase)).Set(1)
	if m.Spec.Data != nil {
		done, err := j.data(ctx, m)
		if err != nil || done {
			return !done || !m.Phase.Terminal(), err
		}
	} else if m.Phase.Terminal() {
		return false, nil
	}
	obs, err := j.w.Store.Observe(ctx, m)
	if err != nil {
		return true, err
	}
	now := time.Now().Truncate(time.Microsecond) // as exact as the database keeps it
	d := migration.Decide(m, obs, now)
	moment := migration.Moment{At: now, State: m.State(), Observation: obs, Decision: d}
	if d.To == "" {
		if m.Phase != migration.Draft && !m.Phase.Terminal() && now.Sub(j.saved) >= momentEvery(now.Sub(m.PhaseSince)) {
			j.saved = now
			return true, j.w.Store.SaveMoment(ctx, m.ID, moment)
		}
		return true, nil
	}
	_, err = j.w.Store.Mutate(ctx, store.Change{ID: j.id, Version: m.Version, Actor: actor, Action: "auto." + string(d.To), Lease: j.lease,
		Guard: store.MomentGuard(m.ID, moment), Apply: func(m *migration.Migration) error { m.Advance(d, obs); return nil }})
	if err == nil {
		j.log.InfoContext(ctx, "moved", "from", m.Phase, "to", d.To, "step", d.Step, "reason", d.Reason)
	}
	return true, err
}

// momentEvery says how often to record that nothing changed. The longer a phase
// takes, the rarer it is, so that a move of weeks doesn't fill the database.
// Nothing is lost by that: each record covers the last hour.
func momentEvery(age time.Duration) time.Duration {
	return min(max(age/60, 2*time.Second), 10*time.Minute)
}

func (j *job) open(ctx context.Context, d *migration.DataMove) (err error) {
	if j.mover == nil {
		j.mover, err = j.w.openMover(ctx, j.id, d)
	}
	return err
}

func (w *Worker) openMover(ctx context.Context, id string, d *migration.DataMove) (*pgmove.Mover, error) {
	o := pgmove.Options{Name: id, Schemas: d.Schemas}
	for ref, dst := range map[string]*string{d.SourceRef: &o.Source, d.TargetRef: &o.Target} {
		v, err := w.Secrets.Get(ref)
		if err != nil {
			return nil, err
		}
		*dst = v
	}
	var err error
	if o.SourceFromTarget, err = w.Secrets.Get(d.SourceFromTargetRef); err != nil {
		return nil, err
	}
	if o.TargetFromSource, err = w.Secrets.Get(d.TargetFromSourceRef); err != nil {
		return nil, err
	}
	return pgmove.Open(ctx, o)
}

// rescue makes the old side writable again when a switch stopped halfway,
// without waiting for the lease of the worker that ran it. The next owner does
// the rest of the cleanup. It must finish before proxies let requests go, so it
// looks often.
func (w *Worker) rescue(ctx context.Context) {
	done := map[string]bool{} // switches that are still listed but need nothing more
	for ctx.Err() == nil {
		ms, err := w.Store.MissedSwitches(ctx)
		if err != nil && ctx.Err() == nil {
			w.Log.WarnContext(ctx, "can't look for unfinished switches", "err", err)
		}
		handled := done
		done = map[string]bool{}
		for _, m := range ms {
			from := pgmove.Source
			if m.Phase == migration.RollingBack {
				from = pgmove.Target
			}
			if handled[m.Hold.ID] || m.Spec.Data == nil {
				done[m.Hold.ID] = true
				continue
			}
			if err := w.unblock(ctx, m, from); err != nil {
				w.errs.WithLabelValues(m.ID).Inc()
				w.Log.ErrorContext(ctx, "can't make the database writable after an unfinished switch", "migration", m.ID, "err", err)
				continue
			}
			done[m.Hold.ID] = true
			w.Log.InfoContext(ctx, "made the database writable after an unfinished switch", "migration", m.ID, "database", from.String())
		}
		select {
		case <-ctx.Done():
		case <-time.After(rescueEvery):
		}
	}
}

func (w *Worker) unblock(ctx context.Context, m migration.Migration, s pgmove.Side) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	mv, err := w.openMover(ctx, m.ID, m.Spec.Data)
	if err != nil {
		return err
	}
	defer mv.Close()
	return mv.UnblockSwitch(ctx, s, m.Hold.ID)
}

// data does the database work for the current phase. It returns true when the
// general rules shouldn't run this time.
func (j *job) data(ctx context.Context, m migration.Migration) (handled bool, err error) {
	st, err := j.w.Store.DataStatus(ctx, j.id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	save := func() error { return j.w.Store.SaveDataStatus(ctx, j.id, st) }
	if err := j.open(ctx, m.Spec.Data); err != nil {
		if m.Phase == migration.ShadowPhase || m.Phase == migration.CanaryPhase {
			st.PreflightOK, st.Problems = false, []string{"Ferry can't read a database secret: " + err.Error()}
			return false, save()
		}
		return false, err
	}
	switch m.Phase {
	case migration.ShadowPhase, migration.CanaryPhase:
		if st.PreflightOK || time.Since(j.checkedAt) < 15*time.Second {
			return false, nil
		}
		j.checkedAt = time.Now()
		return false, j.preflight(ctx, &st, save)

	case migration.Replicating:
		if !st.CopyDone { // the databases may have changed since the first check
			if err := j.preflight(ctx, &st, save); err != nil || !st.PreflightOK {
				return !st.PreflightOK, err
			}
			sctx, cancel := context.WithTimeout(ctx, copyStart)
			err := j.mover.At(m.Version).StartCopy(sctx)
			cancel()
			if err != nil {
				return false, err
			}
		}
		s, err := j.mover.Status(ctx, pgmove.Target)
		if err != nil {
			return false, err
		}
		if s.Errors > 0 && !s.CopyDone {
			j.log.WarnContext(ctx, "PostgreSQL reported replication errors; see the new database's log", "errors", s.Errors)
		}
		st.CopyDone, st.LagBytes = s.CopyDone, s.LagBytes
		j.w.lag.WithLabelValues(j.id).Set(float64(s.LagBytes))
		return false, save()

	case migration.Verifying, migration.Ready:
		// Undoing a switch can fail while a database can't be reached.
		if changed, err := j.mover.At(m.Version).Restore(ctx); err != nil {
			return false, err
		} else if changed {
			j.log.WarnContext(ctx, "finished undoing an earlier switch")
		}
		s, err := j.mover.Status(ctx, pgmove.Target)
		if err != nil {
			return false, err
		}
		st.LagBytes = s.LagBytes
		j.w.lag.WithLabelValues(j.id).Set(float64(s.LagBytes))
		if err := j.verify(ctx, &st); err != nil {
			return false, err
		}
		if err := save(); err != nil {
			return false, err
		}
		if m.Phase == migration.Ready && st.Differences > 0 {
			_, err := j.change(ctx, m, "auto.verifying", func(m *migration.Migration) error {
				m.Phase, m.RequestedBy, m.Reason = migration.Verifying, "", fmt.Sprintf("a later check found %d different rows", st.Differences)
				return nil
			})
			return true, err
		}
		return false, nil

	case migration.Cutover:
		return true, j.cutover(ctx, m, st)

	case migration.Observing:
		if !m.OnNewData {
			return false, nil
		}
		if m.RollbackAsked {
			_, err := j.change(ctx, m, "auto.rolling_back", func(m *migration.Migration) error {
				m.Phase, m.RollbackAsked = migration.RollingBack, false
				return nil
			})
			return true, err
		}
		if st.Cleaned == "" {
			if err := j.mover.At(m.Version).AfterSwitch(ctx); err != nil {
				j.log.WarnContext(ctx, "cleanup after the switch will be repeated", "err", err)
			} else {
				st.Cleaned = "switched"
			}
		}
		if s, err := j.mover.Status(ctx, pgmove.Source); err != nil {
			j.log.ErrorContext(ctx, "changes aren't reaching the old database, so a rollback isn't possible", "err", err)
		} else {
			st.LagBytes = s.LagBytes
			j.w.lag.WithLabelValues(j.id).Set(float64(s.LagBytes))
		}
		return false, save()

	case migration.RollingBack:
		return true, j.rollback(ctx, m)

	case migration.RolledBack, migration.Finalised:
		if st.Cleaned != "done" {
			live := pgmove.Source
			if m.Phase == migration.Finalised {
				live = pgmove.Target
			}
			// A rollback before copying started has nothing to clean.
			if err := j.mover.At(m.Version).Finish(ctx, live); err != nil {
				return false, err
			}
			st.Cleaned = "done"
			return true, save()
		}
		return true, nil
	}
	return false, nil
}

func (j *job) preflight(ctx context.Context, st *store.DataStatus, save func() error) error {
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	problems, err := j.mover.Preflight(pctx)
	if err != nil {
		j.log.WarnContext(ctx, "database checks failed", "err", err)
		problems = []string{"Ferry can't reach a database. The worker's log has the details."}
	}
	st.PreflightOK, st.Problems = len(problems) == 0, problems
	return save()
}

// verify compares all rows in the background and picks up the result later, so
// a long check never delays health decisions.
func (j *job) verify(ctx context.Context, st *store.DataStatus) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.verifyErr; err != nil {
		j.verifyErr = nil
		return err
	}
	if r := j.verified; r != nil {
		st.VerifiedAt, st.RowsChecked, st.Differences, st.Examples = r.VerifiedAt, r.RowsChecked, r.Differences, r.Examples
		j.verified = nil
		j.w.diffs.WithLabelValues(j.id).Set(float64(r.Differences))
	}
	fresh := verifyMaxAge / 2
	if st.Differences > 0 {
		fresh = 30 * time.Second
	}
	if j.verifying || (st.VerifiedAt != nil && time.Since(*st.VerifiedAt) < fresh) {
		return nil
	}
	j.verifying = true
	first := st.VerifiedAt == nil
	j.wg.Go(func() {
		start := time.Now()
		var err error
		if first { // the switch can't happen until this has finished
			var without []string
			if without, err = j.mover.Analyze(ctx); len(without) > 0 {
				j.log.WarnContext(ctx, "no statistics for some tables, so queries may be slow after the switch; run ANALYZE as their owner", "tables", without)
			}
		}
		var res pgmove.Result
		if err == nil {
			res, err = j.mover.Verify(ctx)
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		j.verifying = false
		if err != nil {
			if ctx.Err() == nil {
				j.verifyErr = err
			}
			return
		}
		now := time.Now()
		j.verified = &store.DataStatus{VerifiedAt: &now, RowsChecked: res.Rows, Differences: res.Differences, Examples: res.Examples}
		j.log.InfoContext(ctx, "rows compared", "rows", res.Rows, "differences", res.Differences, "took", time.Since(start).String())
	})
	return nil
}

// stopSwitch leaves the cutover phase without having switched.
func stopSwitch(m *migration.Migration, reason string) {
	m.Hold, m.RequestedBy, m.ApprovedBy, m.Reason = nil, "", "", reason
	if m.RollbackAsked {
		m.Phase, m.RollbackAsked = migration.RolledBack, false
	} else {
		m.Phase = migration.Ready
	}
}

func (j *job) cutover(ctx context.Context, m migration.Migration, st store.DataStatus) error {
	if m.Hold != nil { // the previous worker stopped in the middle
		return j.undo(ctx, m, pgmove.Source)
	}
	refuse := func(why string) error {
		_, err := j.change(ctx, m, "cutover.refused", func(m *migration.Migration) error { stopSwitch(m, why); return nil })
		return err
	}
	obs, err := j.w.Store.Observe(ctx, m)
	if err != nil {
		return err
	}
	switch {
	case m.RollbackAsked:
		return refuse("a rollback was requested")
	case st.VerifiedAt == nil || time.Since(*st.VerifiedAt) > verifyMaxAge || st.Differences > 0:
		return refuse("the last row check is too old or found differences")
	case obs.StaleProxies > 0 && time.Since(m.PhaseSince) > 5*time.Second:
		return refuse("not every proxy is reporting")
	case obs.Proxies < m.Spec.MinProxies || obs.StaleProxies > 0:
		if time.Since(m.PhaseSince) > 10*time.Second {
			return refuse("not enough proxies are reporting")
		}
		return nil // proxies need a moment to see the new phase
	}
	rctx, cancel := context.WithTimeout(ctx, reverseStart)
	defer cancel()
	if err := j.mover.StartReverse(rctx); err != nil {
		return errors.Join(err, refuse("the way back to the old database could not be prepared"))
	}
	s, err := j.mover.Status(ctx, pgmove.Target)
	if err != nil {
		return err
	}
	if s.LagBytes > m.Spec.Data.MaxLagBytes {
		if time.Since(m.PhaseSince) > 30*time.Second {
			return refuse("replication is too far behind")
		}
		return nil
	}
	return j.runSwitch(ctx, m, pgmove.Source)
}

func (j *job) rollback(ctx context.Context, m migration.Migration) error {
	if m.Hold != nil {
		return j.undo(ctx, m, pgmove.Target)
	}
	return j.runSwitch(ctx, m, pgmove.Target)
}

func (j *job) runSwitch(ctx context.Context, m migration.Migration, from pgmove.Side) error {
	start := time.Now()
	// Shutting down must not interrupt a switch, which takes at most 3 seconds.
	id := rand.Text()
	ctx, span := tracer.Start(ctx, "switch database", trace.WithAttributes(attribute.String("ferry.migration", j.id), attribute.String("ferry.switch", id), attribute.String("ferry.request_id", httpx.RequestID(ctx))))
	err := cutover.Run(context.WithoutCancel(ctx), j.mover.At(m.Version), &control{j, from, m.Version}, id, from, m.Spec.Data.HoldLimit.D())
	if err != nil {
		span.SetStatus(codes.Error, "not switched")
	}
	span.End()
	if err == nil {
		j.w.hold.Observe(time.Since(start).Seconds())
		j.log.InfoContext(ctx, "switched", "switch", id, "away_from", from.String(), "took", time.Since(start).String())
	}
	return err
}

// undo cleans up a switch that another worker left. The state is read under a
// lock, and the lease has changed hands, so the old attempt can't commit now.
func (j *job) undo(ctx context.Context, m migration.Migration, from pgmove.Side) error {
	c := &control{j, from, m.Hold.Turn}
	done, err := c.Committed(ctx, m.Hold.ID)
	if err != nil || done {
		return err
	}
	return cutover.Undo(ctx, j.mover.At(m.Hold.Turn), c, m.Hold.ID, from, "the worker stopped during the switch")
}

// control connects a switch to the control database.
type control struct {
	j    *job
	from pgmove.Side
	// turn is the version the owner read before the switch. Every change raises
	// the version, so a later switch always has a higher one.
	turn int64
}

func (c *control) mutate(ctx context.Context, action string, guard func(*store.Change), apply func(*migration.Migration) error) error {
	ch := store.Change{ID: c.j.id, Actor: actor, Action: action, Lease: c.j.lease, Apply: apply}
	if guard != nil {
		guard(&ch)
	}
	_, err := c.j.w.Store.Mutate(ctx, ch)
	return err
}

func (c *control) switching(m *migration.Migration) bool {
	return m.Phase == migration.Cutover && c.from == pgmove.Source || m.Phase == migration.RollingBack && c.from == pgmove.Target
}

var errSuperseded = errors.New("the switch is no longer wanted")

func (c *control) Hold(ctx context.Context, id string, limit time.Duration) error {
	var now time.Time
	return c.mutate(ctx, "switch.hold", func(ch *store.Change) {
		ch.Guard = func(ctx context.Context, tx pgx.Tx) (err error) {
			now, err = store.Now(ctx, tx)
			return err
		}
	}, func(m *migration.Migration) error {
		if !c.switching(m) || m.Hold != nil || m.RollbackAsked {
			return errSuperseded
		}
		m.Hold = &migration.Hold{ID: id, Limit: migration.Duration(limit), CommitBy: now.Add(migration.CommitWithin(limit)), Turn: c.turn}
		return nil
	})
}

func (c *control) Drained(ctx context.Context, id string) (bool, error) {
	m, err := c.j.w.Store.MigrationByID(ctx, c.j.id)
	if err != nil {
		return false, err
	}
	return c.j.w.Store.HoldReady(ctx, c.j.id, id, m.Spec.MinProxies)
}

func (c *control) Commit(ctx context.Context, id string) error {
	return c.mutate(ctx, "switch.commit", func(ch *store.Change) {
		ch.Guard = store.HoldGuard(c.j.id, id, 1)
	}, func(m *migration.Migration) error {
		if !c.switching(m) || m.Hold == nil || m.Hold.ID != id {
			return errSuperseded
		}
		m.Hold = nil
		if c.from == pgmove.Source {
			m.Phase, m.OnNewData, m.Reason = migration.Observing, true, "traffic uses the new database"
		} else {
			m.Phase, m.OnNewData, m.Reason = migration.RolledBack, false, "traffic is back on the old service and database: "+m.Reason
		}
		return nil
	})
}

var errPeek = errors.New("only looking")

func (c *control) Committed(ctx context.Context, _ string) (done bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Taking the row lock waits for a commit that is still in progress.
	err = c.mutate(ctx, "switch.check", func(ch *store.Change) { ch.Lease = nil }, func(m *migration.Migration) error {
		done = !c.switching(m)
		return errPeek
	})
	if errors.Is(err, errPeek) {
		err = nil
	}
	return done, err
}

func (c *control) Release(ctx context.Context, id, reason string) error {
	return c.mutate(ctx, "switch.undone", nil, func(m *migration.Migration) error {
		if !c.switching(m) || (m.Hold != nil && m.Hold.ID != id) {
			return nil
		}
		if c.from == pgmove.Source {
			stopSwitch(m, "the switch was undone: "+reason)
		} else {
			m.Hold = nil // stay in rolling_back and try again
		}
		return nil
	})
}

func (c *control) Record(ctx context.Context, id, step string, took time.Duration, err error) {
	s := store.CutoverStep{HoldID: id, Step: step, OK: err == nil, TookMS: took.Milliseconds()}
	if err != nil {
		s.Detail = err.Error()
	}
	if err := c.j.w.Store.SaveCutoverStep(ctx, c.j.id, s); err != nil {
		c.j.log.WarnContext(ctx, "step not recorded", "err", err)
	}
}
