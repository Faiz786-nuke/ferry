package store

import (
	"context"
	"errors"
	"math"
	"time"

	"ferry/internal/migration"

	"github.com/jackc/pgx/v5"
)

// Buckets are the upper bounds of the latency histogram sent by proxies. A
// final, unbounded bucket follows them.
var Buckets = []time.Duration{
	1 * time.Millisecond, 2 * time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond,
	20 * time.Millisecond, 35 * time.Millisecond, 50 * time.Millisecond, 75 * time.Millisecond,
	100 * time.Millisecond, 150 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond,
	time.Second, 2500 * time.Millisecond, 5 * time.Second, 10 * time.Second,
}

// SideCounts are a proxy's results for one service.
type SideCounts struct {
	Requests int64   `json:"requests"`
	Errors   int64   `json:"errors"`
	Hist     []int64 `json:"hist"`
}

// Report is what a proxy sends about once a second.
type Report struct {
	ProxyID       string `json:"proxy_id"`
	Seq           int64  `json:"seq"`
	ConfigVersion int64  `json:"config_version"`
	HoldID        string `json:"hold_id"`
	HoldState     string `json:"hold_state"`
	BreakerOpen   bool   `json:"breaker_open"`
	// BreakerRun is left out until a breaker opens, so that a control plane of
	// the previous version accepts the report.
	BreakerRun migration.Count `json:"breaker_run,omitzero"`
	Leaving    bool            `json:"leaving"`
	Legacy     SideCounts      `json:"legacy"`
	Candidate  SideCounts      `json:"candidate"`
	Compared   int64           `json:"compared"`
	Mismatched int64           `json:"mismatched"`
	// Answers says which routes differ and how. It is only sent if the control
	// plane asked for it.
	Answers []Comparison `json:"answers,omitempty"`
}

// SaveReport records a report. Sending the same report twice counts it once.
func (s *Store) SaveReport(ctx context.Context, migID string, r Report) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if r.Leaving {
			if _, err := tx.Exec(ctx, `DELETE FROM proxies WHERE migration_id=$1 AND id=$2`, migID, r.ProxyID); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, `INSERT INTO proxies (id, migration_id, config_version, hold_id, hold_state, breaker_open, breaker_run)
			VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (migration_id, id) DO UPDATE SET last_seen=now(), config_version=$3,
			hold_id=$4, hold_state=$5, breaker_open=$6, breaker_run=$7`,
			r.ProxyID, migID, r.ConfigVersion, r.HoldID, r.HoldState, r.BreakerOpen, r.BreakerRun); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO samples (migration_id, proxy_id, seq, config_version, legacy_reqs, legacy_errs, legacy_hist,
			candidate_reqs, candidate_errs, candidate_hist, compared, mismatched)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT DO NOTHING`,
			migID, r.ProxyID, r.Seq, r.ConfigVersion, r.Legacy.Requests, r.Legacy.Errors, r.Legacy.Hist,
			r.Candidate.Requests, r.Candidate.Errors, r.Candidate.Hist, r.Compared, r.Mismatched)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return saveAnswers(ctx, tx, migID, r.ConfigVersion, r.Answers)
	})
}

// PruneSamples deletes old measurements that no rule can still use, and the
// details of migrations that ended 90 days ago. The figures of the performance
// report stay.
func (s *Store) PruneSamples(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `DELETE FROM samples s USING migrations m WHERE m.id=s.migration_id
		AND s.at < LEAST(m.phase_since, now() - interval '2 hours')`)
	if err == nil {
		_, err = s.db.Exec(ctx, `DELETE FROM sessions WHERE expires_at < now()`)
	}
	if err == nil {
		_, err = s.db.Exec(ctx, `DELETE FROM decisions d USING migrations m WHERE m.id=d.migration_id
			AND m.phase IN ('finalised','rolled_back') AND m.updated_at < now() - interval '90 days'`)
	}
	if err == nil {
		_, err = s.db.Exec(ctx, `DELETE FROM performance_slots p USING migrations m WHERE m.id=p.migration_id
			AND m.phase IN ('finalised','rolled_back') AND m.updated_at < now() - interval '90 days'`)
	}
	if err == nil {
		err = s.pruneTrails(ctx)
	}
	return err
}

const (
	quietAfter  = 5 * time.Second
	forgetAfter = 10 * time.Minute
	// Errors are judged over the current step, up to an hour, in up to 60 parts.
	lookBack = time.Hour
	slots    = 60
)

// Observe gathers the facts the rules need.
func (s *Store) Observe(ctx context.Context, m migration.Migration) (o migration.Observation, err error) {
	err = s.db.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE fresh AND current),
			count(*) FILTER (WHERE NOT fresh OR (NOT current AND $3 < now() - $4::interval)),
			coalesce(bool_or(breaker_open AND fresh AND current), false),
			coalesce(sum((breaker_run->>'requests')::bigint) FILTER (WHERE breaker_open AND fresh AND current), 0)::bigint,
			coalesce(sum((breaker_run->>'errors')::bigint) FILTER (WHERE breaker_open AND fresh AND current), 0)::bigint
		FROM (SELECT breaker_open, breaker_run, last_seen > now() - $4::interval AS fresh, config_version >= $2 AS current
			FROM proxies WHERE migration_id=$1 AND last_seen > now() - $5::interval) p`,
		m.ID, m.Version, m.UpdatedAt, quietAfter, forgetAfter).Scan(&o.Proxies, &o.StaleProxies, &o.BreakerOpen,
		&o.BreakerRun.Requests, &o.BreakerRun.Errors)
	if err != nil {
		return o, err
	}
	rows, err := s.db.Query(ctx, `SELECT legacy_reqs, legacy_errs, legacy_hist, candidate_reqs, candidate_errs, candidate_hist
		FROM samples WHERE migration_id=$1 AND at > now() - $2::interval AND config_version >= $3`, m.ID, m.Spec.Health.Window.D(), m.StepVersion)
	if err != nil {
		return o, err
	}
	var lh, ch []int64
	for rows.Next() {
		var l, c SideCounts
		if err := rows.Scan(&l.Requests, &l.Errors, &l.Hist, &c.Requests, &c.Errors, &c.Hist); err != nil {
			rows.Close()
			return o, err
		}
		o.Legacy.Requests += l.Requests
		o.Legacy.Errors += l.Errors
		o.Candidate.Requests += c.Requests
		o.Candidate.Errors += c.Errors
		lh, ch = addHist(lh, l.Hist), addHist(ch, c.Hist)
	}
	if err := rows.Err(); err != nil {
		return o, err
	}
	o.Legacy.P95, o.Candidate.P95 = p95(lh), p95(ch)
	if o.Legacy.Requests < m.Spec.Health.MinRequests && m.BaselineP95 > 0 {
		if o.SteadyP95, err = s.steady(ctx, m); err != nil {
			return o, err
		}
	}
	if o.Recent, err = s.recent(ctx, m); err != nil {
		return o, err
	}
	if err := s.db.QueryRow(ctx, `SELECT coalesce(sum(candidate_reqs),0)::bigint, coalesce(sum(legacy_reqs),0)::bigint, coalesce(sum(legacy_errs),0)::bigint, coalesce(sum(compared),0)::bigint,
		coalesce(sum(mismatched),0)::bigint FROM samples WHERE migration_id=$1 AND config_version >= $2`,
		m.ID, m.StepVersion).Scan(&o.StepRequests, &o.StepLegacy.Requests, &o.StepLegacy.Errors, &o.Compared, &o.Mismatched); err != nil {
		return o, err
	}
	d, err := s.DataStatus(ctx, m.ID)
	if errors.Is(err, ErrNotFound) {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	o.Data = &migration.DataObservation{PreflightOK: d.PreflightOK, CopyDone: d.CopyDone, LagBytes: d.LagBytes,
		Verified: d.VerifiedAt != nil, Differences: d.Differences}
	return o, nil
}

// steady finds the lowest p95 of the new service in the last few health
// windows, or zero if one of them has too few requests to tell.
func (s *Store) steady(ctx context.Context, m migration.Migration) (time.Duration, error) {
	rows, err := s.db.Query(ctx, `SELECT floor(extract(epoch FROM now() - at) / $2::float8)::int, candidate_hist
		FROM samples WHERE migration_id=$1 AND at > now() - $3::interval AND at <= now() AND config_version >= $4 AND candidate_reqs > 0`,
		m.ID, m.Spec.Health.Window.D().Seconds(), migration.SteadyWindows*m.Spec.Health.Window.D(), m.StepVersion)
	if err != nil {
		return 0, err
	}
	var windows [migration.SteadyWindows][]int64
	var i int
	var h []int64
	if _, err := pgx.ForEachRow(rows, []any{&i, &h}, func() error {
		if i >= 0 && i < len(windows) {
			windows[i] = addHist(windows[i], h)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	lowest := time.Duration(math.MaxInt64)
	for _, w := range windows {
		var n int64
		for _, x := range w {
			n += x
		}
		if n < m.Spec.Health.MinRequests {
			return 0, nil
		}
		lowest = min(lowest, p95(w))
	}
	return lowest, nil
}

// recent splits the results of the current step into equal stretches of time.
func (s *Store) recent(ctx context.Context, m migration.Migration) (out []migration.Slot, err error) {
	rows, err := s.db.Query(ctx, `WITH w AS (SELECT greatest($2::timestamptz, now() - $4::interval) AS start),
			x AS (SELECT start, greatest(extract(epoch FROM now() - start) / $5, 1) AS width FROM w)
		SELECT sum(legacy_reqs)::bigint, sum(legacy_errs)::bigint, sum(candidate_reqs)::bigint, sum(candidate_errs)::bigint
		FROM samples, x WHERE migration_id=$1 AND at >= start AND config_version >= $3 AND legacy_reqs + candidate_reqs > 0
		GROUP BY floor(extract(epoch FROM at - start) / width) ORDER BY floor(extract(epoch FROM at - start) / width)`,
		m.ID, m.PhaseSince, m.StepVersion, lookBack, slots)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var x migration.Slot
		if err := rows.Scan(&x.Old.Requests, &x.Old.Errors, &x.New.Requests, &x.New.Errors); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// TrafficPoint is the traffic of all proxies during one stretch of time.
type TrafficPoint struct {
	At                time.Time
	Legacy, Candidate migration.Side
}

// Traffic returns the last n finished stretches of the given length, oldest
// first. Stretches without any report are left out.
func (s *Store) Traffic(ctx context.Context, id string, step time.Duration, n int) (ps []TrafficPoint, err error) {
	rows, err := s.db.Query(ctx, `SELECT slot, legacy_reqs, legacy_errs, legacy_hist, candidate_reqs, candidate_errs, candidate_hist
		FROM (SELECT *, floor(extract(epoch FROM at) / $2)::bigint AS slot, floor(extract(epoch FROM now()) / $2)::bigint AS this
			FROM samples WHERE migration_id=$1 AND at > now() - $3::interval) t
		WHERE slot < this AND slot >= this - $4 ORDER BY slot`, id, step.Seconds(), step*time.Duration(n+1), n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lh, ch []int64
	last := int64(-1)
	for rows.Next() {
		var slot int64
		var l, c SideCounts
		if err := rows.Scan(&slot, &l.Requests, &l.Errors, &l.Hist, &c.Requests, &c.Errors, &c.Hist); err != nil {
			return nil, err
		}
		if slot != last {
			ps, lh, ch, last = append(ps, TrafficPoint{At: time.Unix(0, slot*int64(step)).UTC()}), nil, nil, slot
		}
		p := &ps[len(ps)-1]
		p.Legacy.Requests += l.Requests
		p.Legacy.Errors += l.Errors
		p.Candidate.Requests += c.Requests
		p.Candidate.Errors += c.Errors
		lh, ch = addHist(lh, l.Hist), addHist(ch, c.Hist)
		p.Legacy.P95, p.Candidate.P95 = p95(lh), p95(ch)
	}
	return ps, rows.Err()
}

func addHist(sum, h []int64) []int64 {
	if sum == nil {
		sum = make([]int64, len(Buckets)+1)
	}
	for i := range min(len(sum), len(h)) {
		sum[i] += h[i]
	}
	return sum
}

// p95 returns the upper bound of the bucket holding the 95th percentile.
func p95(h []int64) time.Duration {
	var total, seen int64
	for _, n := range h {
		total += n
	}
	if total == 0 {
		return 0
	}
	for i, n := range h {
		if seen += n; float64(seen) >= 0.95*float64(total) {
			if i < len(Buckets) {
				return Buckets[i]
			}
			break
		}
	}
	return 2 * Buckets[len(Buckets)-1]
}

// DataStatus is the progress of a database move.
type DataStatus struct {
	PreflightOK bool       `json:"preflight_ok"`
	Problems    []string   `json:"problems"`
	CopyDone    bool       `json:"copy_done"`
	LagBytes    int64      `json:"lag_bytes"`
	VerifiedAt  *time.Time `json:"verified_at"`
	RowsChecked int64      `json:"rows_checked"`
	Differences int64      `json:"differences"`
	Examples    []string   `json:"examples"`
	// Cleaned records which cleanup has finished: "", "switched" or "done".
	Cleaned   string    `json:"-"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DataStatus loads the latest progress.
func (s *Store) DataStatus(ctx context.Context, id string) (d DataStatus, err error) {
	err = s.db.QueryRow(ctx, `SELECT preflight_ok, problems, copy_done, lag_bytes, verified_at, rows_checked, differences, examples, cleaned, updated_at
		FROM data_status WHERE migration_id=$1`, id).Scan(&d.PreflightOK, &d.Problems, &d.CopyDone, &d.LagBytes, &d.VerifiedAt, &d.RowsChecked,
		&d.Differences, &d.Examples, &d.Cleaned, &d.UpdatedAt)
	return d, translate(err)
}

// SaveDataStatus replaces the progress.
func (s *Store) SaveDataStatus(ctx context.Context, id string, d DataStatus) error {
	if d.Examples == nil {
		d.Examples = []string{}
	}
	if d.Problems == nil {
		d.Problems = []string{}
	}
	_, err := s.db.Exec(ctx, `INSERT INTO data_status (migration_id, copy_done, lag_bytes, verified_at, rows_checked, differences, examples, preflight_ok, problems, cleaned)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT (migration_id) DO UPDATE SET copy_done=$2, lag_bytes=$3, verified_at=$4,
		rows_checked=$5, differences=$6, examples=$7, preflight_ok=$8, problems=$9, cleaned=$10, updated_at=now()`,
		id, d.CopyDone, d.LagBytes, d.VerifiedAt, d.RowsChecked, d.Differences, d.Examples, d.PreflightOK, d.Problems, d.Cleaned)
	return err
}

// Proxy is one registered proxy.
type Proxy struct {
	ID            string    `json:"id"`
	LastSeen      time.Time `json:"last_seen"`
	ConfigVersion int64     `json:"config_version"`
	HoldID        string    `json:"hold_id"`
	HoldState     string    `json:"hold_state"`
	BreakerOpen   bool      `json:"breaker_open"`
	Quiet         bool      `json:"quiet"`
}

// Proxies lists the proxies seen recently.
func (s *Store) Proxies(ctx context.Context, id string) ([]Proxy, error) {
	rows, err := s.db.Query(ctx, `SELECT id, last_seen, config_version, hold_id, hold_state, breaker_open,
		last_seen < now() - $2::interval FROM proxies WHERE migration_id=$1 AND last_seen > now() - $3::interval ORDER BY id`,
		id, quietAfter, forgetAfter)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Proxy])
}

// ForgetProxy removes a proxy that an operator knows is gone for good.
func (s *Store) ForgetProxy(ctx context.Context, project, id, proxy, actor string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM proxies WHERE migration_id=$1 AND id=$2 AND last_seen < now() - $3::interval`, id, proxy, quietAfter)
		if err != nil {
			return translate(err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit(ctx, tx, project, &id, actor, "proxy.forgotten", map[string]string{"proxy": proxy})
	})
}

// ErrHoldBroken means a proxy did not confirm, or already released its requests.
var ErrHoldBroken = errors.New("a proxy is not holding requests")

// ErrHoldTooLate means that the time for the switch has passed.
var ErrHoldTooLate = errors.New("the switch took too long")

// Now returns the control database's time.
func Now(ctx context.Context, tx pgx.Tx) (t time.Time, err error) {
	err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&t)
	return t, translate(err)
}

// MissedSwitches lists migrations with a switch that didn't finish in time. It
// can't happen any more: taking the row lock waits for a commit in progress, and
// HoldGuard refuses later ones.
func (s *Store) MissedSwitches(ctx context.Context) (ms []migration.Migration, err error) {
	const missed = ` WHERE hold IS NOT NULL AND (hold->>'commit_by')::timestamptz <= clock_timestamp()`
	var found bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM migrations`+missed+`)`).Scan(&found); err != nil || !found {
		return nil, translate(err)
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+migCols+` FROM migrations`+missed+` FOR UPDATE`)
		if err != nil {
			return err
		}
		ms, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (migration.Migration, error) { return scanMigration(r) })
		return err
	})
	return ms, err
}

// HoldReady reports whether every known proxy has drained. It returns
// ErrHoldBroken as soon as the hold can no longer succeed.
func (s *Store) HoldReady(ctx context.Context, id, holdID string, minProxies int) (bool, error) {
	return holdReady(ctx, s.db, id, holdID, minProxies)
}

// HoldGuard makes a state change conditional on the hold still being complete.
func HoldGuard(id, holdID string, minProxies int) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		var inTime bool
		if err := tx.QueryRow(ctx, `SELECT coalesce((hold->>'commit_by')::timestamptz > clock_timestamp(), false)
			FROM migrations WHERE id=$1`, id).Scan(&inTime); err != nil {
			return translate(err)
		} else if !inTime {
			return ErrHoldTooLate
		}
		ok, err := holdReady(ctx, tx, id, holdID, minProxies)
		if err == nil && !ok {
			err = ErrHoldBroken
		}
		return err
	}
}

func holdReady(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, id, holdID string, minProxies int) (bool, error) {
	var total, drained, expired int
	if err := q.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE hold_id=$2 AND hold_state='drained'),
		count(*) FILTER (WHERE hold_id=$2 AND hold_state='expired')
		FROM proxies WHERE migration_id=$1 AND last_seen > now() - $3::interval`, id, holdID, forgetAfter).Scan(&total, &drained, &expired); err != nil {
		return false, err
	}
	if expired > 0 {
		return false, ErrHoldBroken
	}
	return total >= minProxies && drained == total, nil
}

// CutoverStep is one recorded step of a switch.
type CutoverStep struct {
	HoldID string    `json:"hold_id"`
	Step   string    `json:"step"`
	OK     bool      `json:"ok"`
	Detail string    `json:"detail"`
	TookMS int64     `json:"took_ms"`
	At     time.Time `json:"at"`
}

// SaveCutoverStep appends to the record.
func (s *Store) SaveCutoverStep(ctx context.Context, id string, c CutoverStep) error {
	_, err := s.db.Exec(ctx, `INSERT INTO cutover_steps (migration_id, hold_id, step, ok, detail, took_ms)
		VALUES ($1,$2,$3,$4,$5,$6)`, id, c.HoldID, c.Step, c.OK, c.Detail, c.TookMS)
	return err
}

// CutoverSteps lists recorded steps, oldest first.
func (s *Store) CutoverSteps(ctx context.Context, id string) ([]CutoverStep, error) {
	rows, err := s.db.Query(ctx, `SELECT hold_id, step, ok, detail, took_ms, at FROM (SELECT * FROM cutover_steps
		WHERE migration_id=$1 ORDER BY id DESC LIMIT 100) t ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[CutoverStep])
}
