// Package store is the only code that talks to Ferry's own database.
package store

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"ferry/internal/httpx"
	"ferry/internal/migration"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Errors callers are expected to handle.
var (
	ErrNotFound  = errors.New("not found")
	ErrConflict  = errors.New("the record changed, reload and try again")
	ErrExists    = errors.New("already exists")
	ErrLastAdmin = errors.New("a project needs at least one admin")
	ErrLeaseLost = errors.New("another worker owns this migration")
)

// Store wraps the connection pool.
type Store struct{ db *pgxpool.Pool }

// Open connects and checks the connection.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid control database address")
	}
	if cfg.ConnConfig.RuntimeParams["statement_timeout"] == "" {
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = "10000"
	}
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("control database: %w", err)
	}
	return &Store{db: db}, nil
}

// Close releases every connection.
func (s *Store) Close() { s.db.Close() }

// Ping checks the database for readiness probes.
func (s *Store) Ping(ctx context.Context) error { return s.db.Ping(ctx) }

func (s *Store) provider() (*goose.Provider, func(), error) {
	files, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return nil, nil, err
	}
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(1, 120))
	if err != nil {
		return nil, nil, err
	}
	db := stdlib.OpenDBFromPool(s.db)
	p, err := goose.NewProvider(goose.DialectPostgres, db, files, goose.WithSessionLocker(locker))
	return p, func() { _ = db.Close() }, err
}

// Migrate brings the schema up to date. A database lock makes it safe to run
// from several replicas at once.
func (s *Store) Migrate(ctx context.Context) error {
	p, done, err := s.provider()
	if err != nil {
		return err
	}
	defer done()
	_, err = p.Up(ctx)
	return err
}

// MigrateTo moves the schema to one version. Used by tests and release rollbacks.
func (s *Store) MigrateTo(ctx context.Context, version int64) error {
	p, done, err := s.provider()
	if err != nil {
		return err
	}
	defer done()
	cur, err := p.GetDBVersion(ctx)
	if err != nil {
		return err
	}
	if version < cur {
		_, err = p.DownTo(ctx, version)
	} else {
		_, err = p.UpTo(ctx, version)
	}
	return err
}

func (s *Store) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.db, fn)
}

func translate(err error) error {
	var pe *pgconn.PgError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case errors.As(err, &pe) && pe.Code == "23505":
		return ErrExists
	case errors.As(err, &pe) && pe.Code == "22P02": // malformed uuid
		return ErrNotFound
	}
	return err
}

func audit(ctx context.Context, tx pgx.Tx, project string, mig *string, actor, action string, detail any) error {
	if detail == nil {
		detail = struct{}{}
	}
	b, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_events (project_id, migration_id, actor, action, detail, request_id)
		VALUES ($1,$2,$3,$4,$5,$6)`, project, mig, actor, action, b, httpx.RequestID(ctx))
	return err
}

const migCols = `id::text, project_id::text, name, spec, phase, step, version, phase_since, step_version, on_new_data,
	paused, rollback_asked, requested_by, approved_by, reason, hold, created_at, updated_at, baseline, baseline_p95`

func scanMigration(row pgx.Row) (migration.Migration, error) {
	var m migration.Migration
	err := row.Scan(&m.ID, &m.ProjectID, &m.Name, &m.Spec, &m.Phase, &m.Step, &m.Version, &m.PhaseSince, &m.StepVersion,
		&m.OnNewData, &m.Paused, &m.RollbackAsked, &m.RequestedBy, &m.ApprovedBy, &m.Reason, &m.Hold,
		&m.CreatedAt, &m.UpdatedAt, &m.Baseline, &m.BaselineP95)
	return m, translate(err)
}

// CreateMigration stores a new draft.
func (s *Store) CreateMigration(ctx context.Context, project, name string, spec migration.Spec, actor string) (m migration.Migration, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if m, err = scanMigration(tx.QueryRow(ctx, `INSERT INTO migrations (project_id, name, spec)
			VALUES ($1,$2,$3) RETURNING `+migCols, project, name, spec)); err != nil {
			return err
		}
		return audit(ctx, tx, project, &m.ID, actor, "migration.created", map[string]string{"name": name})
	})
	return m, err
}

// Migration loads one migration of a project.
func (s *Store) Migration(ctx context.Context, project, id string) (migration.Migration, error) {
	return scanMigration(s.db.QueryRow(ctx, `SELECT `+migCols+` FROM migrations WHERE id=$1 AND project_id=$2`, id, project))
}

// MigrationByID is for the worker, which serves every project.
func (s *Store) MigrationByID(ctx context.Context, id string) (migration.Migration, error) {
	return scanMigration(s.db.QueryRow(ctx, `SELECT `+migCols+` FROM migrations WHERE id=$1`, id))
}

// Migrations lists a project's migrations, newest first.
func (s *Store) Migrations(ctx context.Context, project string) ([]migration.Migration, error) {
	return s.list(ctx, `SELECT `+migCols+` FROM migrations WHERE project_id=$1 ORDER BY created_at DESC LIMIT 200`, project)
}

// RecentMigrations lists the migrations of some projects that changed last.
func (s *Store) RecentMigrations(ctx context.Context, projects []string, limit int) ([]migration.Migration, error) {
	return s.list(ctx, `SELECT `+migCols+` FROM migrations WHERE project_id=ANY($1::uuid[]) ORDER BY updated_at DESC LIMIT $2`, projects, limit)
}

// ActiveMigrations lists those that need a worker. Recently ended ones are
// included so that cleanup can finish.
func (s *Store) ActiveMigrations(ctx context.Context) ([]migration.Migration, error) {
	return s.list(ctx, `SELECT `+migCols+` FROM migrations WHERE phase <> 'draft'
		AND (phase NOT IN ('finalised','rolled_back') OR updated_at > now() - interval '1 day') ORDER BY created_at`)
}

func (s *Store) list(ctx context.Context, q string, args ...any) ([]migration.Migration, error) {
	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return nil, translate(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (migration.Migration, error) { return scanMigration(r) })
	return out, translate(err)
}

// Change describes one state change.
type Change struct {
	ID string
	// Version must match unless it is zero.
	Version int64
	Actor   string
	Action  string
	Detail  any
	// Lease, when set, must still be held when the change commits.
	Lease *Lease
	// Guard runs inside the transaction and can veto the change.
	Guard func(ctx context.Context, tx pgx.Tx) error
	// Apply edits the locked, current state.
	Apply func(m *migration.Migration) error
}

// Mutate is the only way migration state changes. The new state and its audit
// entry commit together or not at all.
func (s *Store) Mutate(ctx context.Context, c Change) (m migration.Migration, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if m, err = scanMigration(tx.QueryRow(ctx, `SELECT `+migCols+` FROM migrations WHERE id=$1 FOR UPDATE`, c.ID)); err != nil {
			return err
		}
		if c.Version != 0 && c.Version != m.Version {
			return ErrConflict
		}
		if c.Lease != nil {
			var ok bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM leases WHERE migration_id=$1 AND holder=$2
				AND epoch=$3 AND expires_at > clock_timestamp())`, c.ID, c.Lease.Holder, c.Lease.Epoch).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return ErrLeaseLost
			}
		}
		if c.Guard != nil {
			if err := c.Guard(ctx, tx); err != nil {
				return err
			}
		}
		before := m
		if err := c.Apply(&m); err != nil {
			return err
		}
		if err := forgetPerformance(ctx, tx, before, m); err != nil {
			return err
		}
		if err := forgetAnswers(ctx, tx, m); err != nil {
			return err
		}
		if m.Phase != before.Phase && !migration.CanMove(before.Phase, m.Phase) {
			return fmt.Errorf("illegal move from %s to %s", before.Phase, m.Phase)
		}
		restart := m.Phase != before.Phase || m.Step != before.Step || !m.PhaseSince.Equal(before.PhaseSince)
		m, err = scanMigration(tx.QueryRow(ctx, `UPDATE migrations SET spec=$2, phase=$3, step=$4, version=version+1,
			phase_since = CASE WHEN $5 THEN now() ELSE phase_since END, step_version = CASE WHEN $5 THEN version+1 ELSE step_version END, on_new_data=$6, paused=$7, rollback_asked=$8,
			requested_by=$9, approved_by=$10, reason=$11, hold=$12, baseline=$13, baseline_p95=$14, updated_at=now() WHERE id=$1 RETURNING `+migCols,
			c.ID, m.Spec, m.Phase, m.Step, restart, m.OnNewData, m.Paused, m.RollbackAsked, m.RequestedBy, m.ApprovedBy, m.Reason, m.Hold, m.Baseline, int64(m.BaselineP95)))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, changedChannel, m.ID); err != nil { // sent when this commits
			return err
		}
		return audit(ctx, tx, m.ProjectID, &m.ID, c.Actor, c.Action, map[string]any{
			"from": before.Phase, "to": m.Phase, "step": m.Step, "version": m.Version, "reason": m.Reason, "detail": c.Detail})
	})
	return m, err
}

// Lease is exclusive ownership of a migration for a short time.
type Lease struct {
	MigrationID, Holder string
	Epoch               int64
}

// AcquireLease takes or renews a lease. The epoch rises with every new owner.
func (s *Store) AcquireLease(ctx context.Context, id, holder string, ttl time.Duration) (*Lease, error) {
	l := &Lease{MigrationID: id, Holder: holder}
	err := s.db.QueryRow(ctx, `INSERT INTO leases AS l (migration_id, holder, epoch, expires_at)
		VALUES ($1,$2,1,clock_timestamp()+$3)
		ON CONFLICT (migration_id) DO UPDATE SET holder=$2, expires_at=clock_timestamp()+$3,
			epoch = CASE WHEN l.holder=$2 AND l.expires_at > clock_timestamp() THEN l.epoch ELSE l.epoch+1 END
		WHERE l.holder=$2 OR l.expires_at <= clock_timestamp()
		RETURNING epoch`, id, holder, ttl).Scan(&l.Epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLeaseLost
	}
	return l, translate(err)
}

// ReleaseLease lets another worker take over at once.
func (s *Store) ReleaseLease(ctx context.Context, l *Lease) error {
	_, err := s.db.Exec(ctx, `UPDATE leases SET expires_at=clock_timestamp()
		WHERE migration_id=$1 AND holder=$2 AND epoch=$3`, l.MigrationID, l.Holder, l.Epoch)
	return err
}

// Event is one audit entry.
type Event struct {
	ID     int64           `json:"id"`
	Actor  string          `json:"actor"`
	Action string          `json:"action"`
	Detail json.RawMessage `json:"detail"`
	At     time.Time       `json:"at"`
	// RequestID is what the log lines of the API request or worker step have.
	RequestID string `json:"request_id,omitempty"`
}

// Events lists audit entries, newest first. An empty migration means the whole project.
func (s *Store) Events(ctx context.Context, project, mig string, before int64, limit int) ([]Event, error) {
	rows, err := s.db.Query(ctx, `SELECT id, actor, action, detail, at, request_id FROM audit_events
		WHERE project_id=$1 AND ($2='' OR migration_id::text=$2) AND ($3=0 OR id<$3) ORDER BY id DESC LIMIT $4`,
		project, mig, before, limit)
	if err != nil {
		return nil, translate(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
	return out, translate(err)
}

// Activity is an audit entry with the migration it belongs to, if any.
type Activity struct {
	Event
	ProjectID   string  `json:"project_id"`
	MigrationID *string `json:"migration_id,omitempty"`
	Migration   *string `json:"migration,omitempty"`
}

// Activity lists what happened in projects, newest first.
func (s *Store) Activity(ctx context.Context, projects []string, before int64, limit int) ([]Activity, error) {
	rows, err := s.db.Query(ctx, `SELECT e.id, e.actor, e.action, e.detail, e.at, e.request_id, e.project_id::text, m.id::text, m.name
		FROM audit_events e LEFT JOIN migrations m ON m.id=e.migration_id
		WHERE e.project_id=ANY($1::uuid[]) AND ($2=0 OR e.id<$2) ORDER BY e.id DESC LIMIT $3`, projects, before, limit)
	if err != nil {
		return nil, translate(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Activity])
	return out, translate(err)
}
