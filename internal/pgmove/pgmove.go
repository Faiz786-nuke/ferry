// Package pgmove copies a PostgreSQL database to another server, keeps both in
// step, and provides the write block that makes a switch safe.
//
// Changes flow both ways through logical replication with origin = none: each
// server forwards only what applications wrote to it, so changes never loop.
package pgmove

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Side is one of the two databases.
type Side int

// The old database is the source and the new one is the target.
const (
	Source Side = iota
	Target
)

// Other returns the opposite side.
func (s Side) Other() Side { return 1 - s }

func (s Side) String() string { return [...]string{"old database", "new database"}[s] }

// Options configures a Mover.
type Options struct {
	// Name makes object names unique. Only letters and digits are kept.
	Name                               string
	Source, Target                     string
	SourceFromTarget, TargetFromSource string
	Schemas                            []string
}

// Mover owns every statement Ferry runs on a user's databases.
type Mover struct {
	opt Options
	db  [2]*pgxpool.Pool
	// remote[s] is how the other server reaches side s.
	remote [2]string
	sub    [2]string // subscription that receives on side s, also its slot name
	pub    [2]string // publication on side s
	turn   int64
}

// At returns the same mover acting for one version of the migration. A command
// can take effect long after its sender gave up on it, so each database
// remembers the newest version that changed its write block and refuses older
// ones with ErrSuperseded.
func (m *Mover) At(version int64) *Mover {
	c := *m
	c.turn = version
	return &c
}

// ErrSuperseded means that a later version already changed the write block.
var ErrSuperseded = errors.New("a later step of this migration has taken over the database")

const turnTable = `CREATE TABLE IF NOT EXISTS ferry.turn (migration text PRIMARY KEY, version bigint NOT NULL)`

// takeTurn ends a transaction that changes a write block. It comes last, so the
// row is locked only for a moment.
func (m *Mover) takeTurn(ctx context.Context, tx pgx.Tx) error {
	// Databases set up by an older Ferry don't have the table.
	if _, err := tx.Exec(ctx, turnTable); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO ferry.turn AS t VALUES ($1, $2)
		ON CONFLICT (migration) DO UPDATE SET version = excluded.version WHERE t.version <= excluded.version`, m.pub[0], m.turn)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrSuperseded
	}
	return err
}

// OpenPool connects with settings that make values print the same everywhere.
func OpenPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid connection string")
	}
	for k, v := range map[string]string{"application_name": "ferry", "datestyle": "ISO, YMD", "intervalstyle": "postgres",
		"extra_float_digits": "3", "timezone": "UTC", "bytea_output": "hex", "search_path": "pg_catalog"} {
		cfg.ConnConfig.RuntimeParams[k] = v
	}
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.MaxConns = 8
	return pgxpool.NewWithConfig(ctx, cfg)
}

// Open connects to both databases.
func Open(ctx context.Context, o Options) (*Mover, error) {
	id := strings.ToLower(regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(o.Name, ""))
	if id == "" || len(id) > 40 {
		return nil, errors.New("invalid migration name")
	}
	m := &Mover{opt: o, remote: [2]string{o.SourceFromTarget, o.TargetFromSource},
		pub: [2]string{"ferry_fwd_" + id, "ferry_rev_" + id}, sub: [2]string{"ferry_rev_" + id, "ferry_fwd_" + id}}
	for i, dsn := range []string{o.Source, o.Target} {
		db, err := OpenPool(ctx, dsn)
		if err != nil {
			m.Close()
			return nil, fmt.Errorf("%s: %w", Side(i), err)
		}
		m.db[i] = db
	}
	return m, nil
}

// Close releases the connections.
func (m *Mover) Close() {
	for _, d := range m.db {
		if d != nil {
			d.Close()
		}
	}
}

func q(parts ...string) string { return pgx.Identifier(parts).Sanitize() }

func lit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// table is a table with what is needed to copy and compare it.
type table struct {
	schema, name string
	partitioned  bool
	cols         []string
	keys, types  []string
}

func (t table) String() string { return t.schema + "." + t.name }
func (t table) ident() string  { return q(t.schema, t.name) }

func tables(ctx context.Context, db *pgxpool.Pool, schemas []string) ([]table, error) {
	rows, err := db.Query(ctx, `SELECT n.nspname, c.relname, c.relkind = 'p',
			(SELECT array_agg(a.attname::text ORDER BY a.attname) FROM pg_attribute a
				WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped),
			coalesce((SELECT array_agg(a.attname::text ORDER BY k.ord) FROM pg_index i, unnest(i.indkey) WITH ORDINALITY k(num, ord), pg_attribute a
				WHERE i.indrelid=c.oid AND i.indisprimary AND a.attrelid=c.oid AND a.attnum=k.num AND k.ord <= i.indnkeyatts), '{}'),
			coalesce((SELECT array_agg(format_type(a.atttypid, a.atttypmod) ORDER BY k.ord) FROM pg_index i, unnest(i.indkey) WITH ORDINALITY k(num, ord), pg_attribute a
				WHERE i.indrelid=c.oid AND i.indisprimary AND a.attrelid=c.oid AND a.attnum=k.num AND k.ord <= i.indnkeyatts), '{}')
		FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
		WHERE c.relkind IN ('r','p') AND n.nspname = ANY($1) ORDER BY 1, 2`, schemas)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (t table, err error) {
		err = r.Scan(&t.schema, &t.name, &t.partitioned, &t.cols, &t.keys, &t.types)
		return t, err
	})
}

// Preflight returns everything that would make the move fail or lose data.
func (m *Mover) Preflight(ctx context.Context) ([]string, error) {
	var out []string
	bad := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	var collation [2]string
	var shape [2]map[string]string
	for _, s := range []Side{Source, Target} {
		db := m.db[s]
		var version, slots, workers int
		var wal string
		var canSub bool
		var size int64
		if err := db.QueryRow(ctx, `SELECT current_setting('server_version_num')::int, current_setting('wal_level'),
			current_setting('max_replication_slots')::int - (SELECT count(*) FROM pg_replication_slots)::int,
			current_setting('max_logical_replication_workers')::int,
			(SELECT rolsuper OR pg_has_role(current_user, 'pg_create_subscription', 'MEMBER') FROM pg_roles WHERE rolname=current_user),
			pg_database_size(current_database()),
			(SELECT concat_ws('/', pg_encoding_to_char(encoding), datlocprovider, datcollate, datctype, datlocale, datcollversion) FROM
				(SELECT encoding, datlocprovider, datcollate, datctype, datcollversion, to_jsonb(d)->>'datlocale' AS datlocale FROM pg_database d WHERE datname=current_database()) x)`).
			Scan(&version, &wal, &slots, &workers, &canSub, &size, &collation[s]); err != nil {
			return nil, fmt.Errorf("%s: %w", s, err)
		}
		if version < 160000 {
			bad("The %s must run PostgreSQL 16 or later.", s)
		}
		if wal != "logical" {
			bad("The %s needs wal_level = logical.", s)
		}
		if slots < 5 {
			bad("The %s needs at least 5 free replication slots and has %d.", s, slots)
		}
		if workers < 4 {
			bad("The %s needs max_logical_replication_workers of at least 4.", s)
		}
		if !canSub {
			bad("Ferry's user on the %s needs the pg_create_subscription role.", s)
		}
		var err error
		if shape[s], err = schemaShape(ctx, db, m.opt.Schemas); err != nil {
			return nil, err
		}
	}
	if collation[Source] != collation[Target] {
		bad("The databases sort text differently: %s and %s.", collation[Source], collation[Target])
	}

	src := m.db[Source]
	ts, err := tables(ctx, src, m.opt.Schemas)
	if err != nil {
		return nil, err
	}
	if len(ts) == 0 {
		bad("The old database has no tables in %s.", strings.Join(m.opt.Schemas, ", "))
	}
	for _, t := range ts {
		if len(t.keys) == 0 {
			bad("Table %s needs a primary key.", t)
		}
	}
	for _, c := range []struct{ sql, msg string }{
		{`SELECT n.nspname||'.'||c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind='r' AND c.relpersistence='u' AND n.nspname=ANY($1)`, "Table %s is unlogged, so its rows can't be copied."},
		{`SELECT n.nspname||'.'||c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind='r' AND c.relreplident='n' AND n.nspname=ANY($1)`, "Table %s has REPLICA IDENTITY NOTHING, so its updates can't be copied."},
		{`SELECT n.nspname||'.'||c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('r','p') AND n.nspname=ANY($1) AND NOT pg_has_role(current_user, c.relowner, 'MEMBER')`, "Ferry's user must own table %s."},
		{`SELECT DISTINCT n.nspname::text FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('r','p') AND NOT n.nspname=ANY($1) AND n.nspname NOT IN ('ferry','information_schema') AND n.nspname NOT LIKE 'pg\_%'`, "Schema %s has tables but isn't in the list to move."},
		{`SELECT 'x' FROM pg_largeobject_metadata WHERE cardinality($1::text[])>=0 LIMIT 1`, "The old database has large objects, which can't be copied (%s)."},
	} {
		rows, err := src.Query(ctx, c.sql, m.opt.Schemas)
		if err != nil {
			return nil, err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			bad(c.msg, n)
		}
	}
	out = append(out, shapeDiff(shape)...)

	started, err := m.hasSubscription(ctx, Target)
	if err != nil {
		return nil, err
	}
	if !started {
		have, err := tables(ctx, m.db[Target], m.opt.Schemas)
		if err != nil {
			return nil, err
		}
		for _, t := range have {
			var any bool
			if err := m.db[Target].QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+t.ident()+")").Scan(&any); err != nil {
				return nil, err
			}
			if any && !t.partitioned {
				bad("Table %s in the new database must be empty.", t)
			}
		}
	}
	return out, nil
}

// schemaShape describes columns, indexes, constraints and triggers.
func schemaShape(ctx context.Context, db *pgxpool.Pool, schemas []string) (map[string]string, error) {
	rows, err := db.Query(ctx, `
		SELECT 'column '||n.nspname||'.'||c.relname||'.'||a.attname,
			concat_ws(' ', format_type(a.atttypid, a.atttypmod), a.attnotnull, a.attidentity, a.attgenerated, pg_get_expr(d.adbin, d.adrelid))
		FROM pg_attribute a JOIN pg_class c ON c.oid=a.attrelid JOIN pg_namespace n ON n.oid=c.relnamespace
		LEFT JOIN pg_attrdef d ON d.adrelid=c.oid AND d.adnum=a.attnum
		WHERE c.relkind IN ('r','p') AND a.attnum>0 AND NOT a.attisdropped AND n.nspname=ANY($1)
		UNION ALL SELECT 'index '||schemaname||'.'||indexname, indexdef FROM pg_indexes WHERE schemaname=ANY($1)
		UNION ALL SELECT 'constraint '||n.nspname||'.'||c.relname||'.'||x.conname, pg_get_constraintdef(x.oid)
		FROM pg_constraint x JOIN pg_class c ON c.oid=x.conrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=ANY($1) AND x.contype <> 'n'
		UNION ALL SELECT 'trigger '||n.nspname||'.'||c.relname||'.'||t.tgname, pg_get_triggerdef(t.oid)
		FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname=ANY($1) AND NOT t.tgisinternal AND t.tgname <> 'ferry_fence'
		UNION ALL SELECT 'sequence '||schemaname||'.'||sequencename, concat_ws(' ', data_type, increment_by) FROM pg_sequences WHERE schemaname=ANY($1)`, schemas)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var k, v string
	_, err = pgx.ForEachRow(rows, []any{&k, &v}, func() error { out[k] = v; return nil })
	return out, err
}

func shapeDiff(s [2]map[string]string) (out []string) {
	for k, v := range s[Source] {
		if w, ok := s[Target][k]; !ok {
			out = append(out, fmt.Sprintf("The new database is missing %s.", k))
		} else if v != w {
			out = append(out, fmt.Sprintf("The databases define %s differently.", k))
		}
	}
	for k := range s[Target] {
		if _, ok := s[Source][k]; !ok {
			out = append(out, fmt.Sprintf("The new database has an extra %s.", k))
		}
	}
	sort.Strings(out)
	if len(out) > 20 {
		out = append(out[:20], fmt.Sprintf("And %d more schema differences.", len(out)-20))
	}
	return out
}

func (m *Mover) hasSubscription(ctx context.Context, s Side) (ok bool, err error) {
	err = m.db[s].QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_subscription s JOIN pg_database d ON d.oid=s.subdbid
		WHERE d.datname=current_database() AND subname=$1)`, m.sub[s]).Scan(&ok)
	return ok, err
}

// support creates Ferry's own schema. A trigger checks the fence row named in
// its argument. A row that a transaction can't see counts as a closed fence, so
// a transaction with an old snapshot can't slip through.
const support = `
CREATE SCHEMA IF NOT EXISTS ferry;
CREATE TABLE IF NOT EXISTS ferry.marker (id text PRIMARY KEY, at timestamptz NOT NULL DEFAULT now());
CREATE TABLE IF NOT EXISTS ferry.fence (id text PRIMARY KEY, expires_at timestamptz);
` + turnTable + `;
CREATE OR REPLACE FUNCTION ferry.fence() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE until timestamptz;
BEGIN
	SELECT expires_at INTO until FROM ferry.fence WHERE id = TG_ARGV[0];
	IF FOUND AND until <= clock_timestamp() THEN RETURN NULL; END IF;
	RAISE EXCEPTION 'writes to this database are blocked by a Ferry migration' USING ERRCODE = 'read_only_sql_transaction';
END $$;`

func (m *Mover) publish(ctx context.Context, s Side) error {
	var exists bool
	if err := m.db[s].QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_publication WHERE pubname=$1)`, m.pub[s]).Scan(&exists); err != nil || exists {
		return err
	}
	ts, err := tables(ctx, m.db[s], m.opt.Schemas)
	if err != nil {
		return err
	}
	names := []string{"ferry.marker"}
	for _, t := range ts {
		if !t.partitioned { // partitions are listed themselves
			names = append(names, t.ident())
		}
	}
	_, err = m.db[s].Exec(ctx, "CREATE PUBLICATION "+q(m.pub[s])+" FOR TABLE "+strings.Join(names, ", "))
	return err
}

// subscribe makes side s receive changes from the other side.
func (m *Mover) subscribe(ctx context.Context, s Side, copyData bool) error {
	exists, err := m.hasSubscription(ctx, s)
	if err != nil || exists {
		return err
	}
	// A crash can leave a slot without its subscription. It must not be reused.
	if err := m.dropSlot(ctx, s); err != nil {
		return err
	}
	// Left to itself, CREATE SUBSCRIPTION creates the slot on the other server
	// in the middle of its own transaction. Creating a slot waits for every open
	// transaction on a server, so two moves in opposite directions could wait
	// for each other for ever.
	if _, err := m.db[s.Other()].Exec(ctx, `SELECT pg_create_logical_replication_slot($1, 'pgoutput')`, m.sub[s]); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("a transaction that is still open on the server of the %s keeps replication from starting: %w", s.Other(), err)
		}
		return fmt.Errorf("replication slot on the %s: %w", s.Other(), err)
	}
	_, err = m.db[s].Exec(ctx, fmt.Sprintf("CREATE SUBSCRIPTION %s CONNECTION %s PUBLICATION %s WITH (create_slot = false, copy_data = %t, origin = none, streaming = parallel)",
		q(m.sub[s]), lit(m.remote[s.Other()]), q(m.pub[s.Other()]), copyData), pgx.QueryExecModeSimpleProtocol)
	return err
}

// dropSlot removes the slot that feeds side s. It lives on the other side.
func (m *Mover) dropSlot(ctx context.Context, s Side) error {
	_, err := m.db[s.Other()].Exec(ctx, `SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name=$1 AND NOT active`, m.sub[s])
	return err
}

// StartCopy begins copying to the new database. It is safe to repeat.
func (m *Mover) StartCopy(ctx context.Context) error {
	for _, db := range m.db {
		if _, err := db.Exec(ctx, support); err != nil {
			return err
		}
	}
	if err := m.publish(ctx, Source); err != nil {
		return err
	}
	started, err := m.hasSubscription(ctx, Target)
	if err != nil || started {
		return err
	}
	// Nothing except replication may write to the new database yet.
	if err := m.Fence(ctx, Target, "copy", 0); err != nil {
		return err
	}
	return m.subscribe(ctx, Target, true)
}

// Analyze collects the statistics that PostgreSQL plans queries with, and
// returns the tables that still have none. They aren't copied, and autovacuum
// gets to a new table later and to a partitioned one never. Without them, the
// first queries after the switch can be far slower than on the old database.
func (m *Mover) Analyze(ctx context.Context) (without []string, err error) {
	ts, err := tables(ctx, m.db[Target], m.opt.Schemas)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		if _, err := m.db[Target].Exec(ctx, "ANALYZE "+t.ident()); err != nil {
			return nil, fmt.Errorf("analyze %s: %w", t, err)
		}
	}
	// PostgreSQL only warns if the user may not analyze a table.
	rows, err := m.db[Target].Query(ctx, `SELECT format('%I.%I', n.nspname, c.relname) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
		WHERE c.relkind IN ('r','p') AND n.nspname = ANY($1) AND c.reltuples < 0 ORDER BY 1`, m.opt.Schemas)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// StartReverse sends later writes on the new database back to the old one. It
// runs before the switch, while there is still nothing to send.
func (m *Mover) StartReverse(ctx context.Context) error {
	if err := m.publish(ctx, Target); err != nil {
		return err
	}
	return m.subscribe(ctx, Source, false)
}

// Status is the state of replication into one side.
type Status struct {
	CopyDone bool
	LagBytes int64
	Errors   int64
}

// Status reports on changes flowing into side s.
func (m *Mover) Status(ctx context.Context, s Side) (st Status, err error) {
	if err = m.db[s].QueryRow(ctx, `SELECT coalesce((SELECT bool_and(r.srsubstate='r') FROM pg_subscription_rel r WHERE r.srsubid=s.oid), false),
			coalesce((SELECT apply_error_count + sync_error_count FROM pg_stat_subscription_stats t WHERE t.subid=s.oid), 0)
		FROM pg_subscription s JOIN pg_database d ON d.oid=s.subdbid WHERE d.datname=current_database() AND s.subname=$1`, m.sub[s]).
		Scan(&st.CopyDone, &st.Errors); err != nil {
		return st, fmt.Errorf("replication into the %s: %w", s, err)
	}
	var lost bool
	if err = m.db[s.Other()].QueryRow(ctx, `SELECT coalesce(pg_wal_lsn_diff(pg_current_wal_lsn(), confirmed_flush_lsn), 0)::bigint, coalesce(wal_status='lost', false)
		FROM pg_replication_slots WHERE slot_name=$1`, m.sub[s]).Scan(&st.LagBytes, &lost); err != nil {
		return st, fmt.Errorf("replication slot on the %s: %w", s.Other(), err)
	}
	if lost {
		return st, fmt.Errorf("the %s discarded changes that were not copied yet; start the data move again", s.Other())
	}
	return st, nil
}

// Fence blocks application writes on one side. Replication still gets through
// because its workers skip ordinary triggers. With a ttl, the block ends by
// itself, so a crash can't leave the database read-only.
//
// Creating a trigger waits for running writers, so once this returns no
// application write is in progress and none can start.
func (m *Mover) Fence(ctx context.Context, s Side, id string, ttl time.Duration) error {
	ts, err := tables(ctx, m.db[s], m.opt.Schemas)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, m.db[s], func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '1500ms'"); err != nil {
			return err
		}
		var b strings.Builder
		for _, t := range ts {
			fmt.Fprintf(&b, "CREATE OR REPLACE TRIGGER ferry_fence BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION ferry.fence(%s);\n", t.ident(), lit(id))
		}
		if _, err := tx.Exec(ctx, b.String()); err != nil {
			return err
		}
		var until *time.Duration
		if ttl > 0 {
			until = &ttl
		}
		if err := m.takeTurn(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO ferry.fence (id, expires_at) VALUES ($1, clock_timestamp() + $2::interval)
			ON CONFLICT (id) DO UPDATE SET expires_at = excluded.expires_at`, id, until)
		return err
	})
}

// ErrFenceExpired means the block may already have let writes through.
var ErrFenceExpired = errors.New("the write block ran out of time")

// KeepFence turns a timed block into a lasting one, but only while it is still
// certain that no write got past it.
func (m *Mover) KeepFence(ctx context.Context, s Side, id string, minLeft time.Duration) error {
	tag, err := m.db[s].Exec(ctx, `UPDATE ferry.fence SET expires_at=NULL WHERE id=$1 AND expires_at > clock_timestamp() + $2::interval`, id, minLeft)
	if err == nil && tag.RowsAffected() != 1 {
		err = ErrFenceExpired
	}
	return err
}

// Unblock lets writes through at once, without waiting for table locks.
func (m *Mover) Unblock(ctx context.Context, s Side) error {
	err := pgx.BeginFunc(ctx, m.db[s], func(tx pgx.Tx) error {
		if err := m.takeTurn(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE ferry.fence SET expires_at='-infinity'`)
		return err
	})
	if c := pgCode(err); c == "3F000" || c == "42P01" { // never set up
		return nil
	}
	return err
}

// Restore repairs what a failed undo has left before the switch: the old
// database must take writes and the new one must not.
func (m *Mover) Restore(ctx context.Context) (changed bool, err error) {
	for _, s := range []Side{Source, Target} {
		var blocked bool
		if err := m.db[s].QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ferry.fence WHERE expires_at IS NULL OR expires_at > clock_timestamp())`).Scan(&blocked); err != nil {
			return changed, err
		}
		switch {
		case s == Source && blocked:
			err = m.Unblock(ctx, s)
		case s == Target && !blocked:
			err = m.Fence(ctx, s, "restored", 0)
		default:
			continue
		}
		if err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// UnblockSwitch ends one switch's block and no other. It names the block, so it
// is safe at any time, even without owning the migration.
func (m *Mover) UnblockSwitch(ctx context.Context, s Side, id string) error {
	_, err := m.db[s].Exec(ctx, `UPDATE ferry.fence SET expires_at='-infinity' WHERE id=$1`, id)
	return err
}

// removeFence drops the triggers. Unblock must come first.
func (m *Mover) removeFence(ctx context.Context, s Side) error {
	rows, err := m.db[s].Query(ctx, `SELECT format('%I.%I', n.nspname, c.relname) FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid
		JOIN pg_namespace n ON n.oid=c.relnamespace WHERE t.tgname='ferry_fence' AND NOT t.tgisinternal`)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, n := range names { // one short lock at a time
		if err := pgx.BeginFunc(ctx, m.db[s], func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '500ms'; DROP TRIGGER IF EXISTS ferry_fence ON "+n); err != nil {
				return err
			}
			return m.takeTurn(ctx, tx)
		}); err != nil {
			return err
		}
	}
	return nil
}

// Marker writes a row that replication carries to the other side.
func (m *Mover) Marker(ctx context.Context, s Side, id string) error {
	_, err := m.db[s].Exec(ctx, `INSERT INTO ferry.marker (id) VALUES ($1)`, id)
	return err
}

// WaitMarker returns when the row has arrived on side s. Commits are applied in
// order, so everything committed before the marker has arrived too.
func (m *Mover) WaitMarker(ctx context.Context, s Side, id string) error {
	for {
		var ok bool
		if err := m.db[s].QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ferry.marker WHERE id=$1)`, id).Scan(&ok); err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for the %s to catch up: %w", s, ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// CopySequences carries ID counters over, which replication doesn't do.
func (m *Mover) CopySequences(ctx context.Context, from Side) error {
	rows, err := m.db[from].Query(ctx, `SELECT format('%I.%I', schemaname, sequencename), last_value FROM pg_sequences
		WHERE schemaname=ANY($1) AND last_value IS NOT NULL`, m.opt.Schemas)
	if err != nil {
		return err
	}
	var names []string
	var values []int64
	var n string
	var v int64
	if _, err := pgx.ForEachRow(rows, []any{&n, &v}, func() error { names, values = append(names, n), append(values, v); return nil }); err != nil {
		return err
	}
	_, err = m.db[from.Other()].Exec(ctx, `SELECT setval(n::regclass, v, true) FROM unnest($1::text[], $2::bigint[]) AS t(n, v)`, names, values)
	return err
}

func (m *Mover) unsubscribe(ctx context.Context, s Side) error {
	exists, err := m.hasSubscription(ctx, s)
	if err != nil {
		return err
	}
	if exists {
		if _, err := m.db[s].Exec(ctx, "DROP SUBSCRIPTION "+q(m.sub[s]), pgx.QueryExecModeSimpleProtocol); err != nil {
			return err
		}
	}
	return nil
}

func (m *Mover) unpublish(ctx context.Context, s Side) error {
	_, err := m.db[s].Exec(ctx, "DROP PUBLICATION IF EXISTS "+q(m.pub[s]))
	return err
}

// AfterSwitch tidies up once the new database is live: the old one stays
// blocked for applications and keeps receiving changes for a rollback.
func (m *Mover) AfterSwitch(ctx context.Context) error {
	return errors.Join(
		m.Fence(ctx, Source, "switched", 0),
		m.unsubscribe(ctx, Target), m.unpublish(ctx, Source),
		m.Unblock(ctx, Target), m.removeFence(ctx, Target))
}

// Finish removes replication and leaves live open for writes. The other
// database stays blocked if it was replaced, so nobody writes to it by mistake.
func (m *Mover) Finish(ctx context.Context, live Side) error {
	var errs []error
	for _, s := range []Side{Source, Target} {
		errs = append(errs, m.unsubscribe(ctx, s), m.unpublish(ctx, s))
		// Covers a server that has already been shut down: a leftover slot
		// would make the other one keep its logs until the disk is full.
		errs = append(errs, m.dropSlot(ctx, s))
	}
	errs = append(errs, m.Unblock(ctx, live), m.removeFence(ctx, live))
	if err := errors.Join(errs...); err != nil {
		return err
	}
	_, err := m.db[live].Exec(ctx, "DROP SCHEMA IF EXISTS ferry CASCADE")
	return err
}
