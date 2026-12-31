// Package trace runs a list of requests against one service and records what it
// answered and which rows it changed. Two traces of the same requests can be
// compared later, so the old service doesn't have to run again for every try.
package trace

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ferry/internal/compare"
	"ferry/internal/replay"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Trace is what one service did. It holds real values: store it privately.
type Trace struct {
	Started time.Time `json:"started"`
	Steps   []Step    `json:"steps"`
}

// Step is the result of one request.
type Step struct {
	Status int               `json:"status"`
	Header map[string]string `json:"header,omitempty"`
	Body   []byte            `json:"body,omitempty"`
	// Rows lists the changed rows by table, in the order they changed.
	Rows map[string][]Row `json:"rows,omitempty"`
	// Failed says that there was no answer.
	Failed bool `json:"failed,omitempty"`
}

// Row is one change.
type Row struct {
	Op  string          `json:"op"`
	Old json.RawMessage `json:"old,omitempty"`
	New json.RawMessage `json:"new,omitempty"`
}

// These headers mean something to clients. Others, such as Date, X-Powered-By
// or Connection, belong to the server program and not to the service.
var headers = []string{"Content-Type", "Location", "Cache-Control", "Content-Disposition", "Set-Cookie", "Www-Authenticate",
	"Retry-After", "Allow", "Link", "Access-Control-Allow-Origin", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers",
	"Access-Control-Allow-Credentials", "Access-Control-Expose-Headers", "Access-Control-Max-Age",
	"Content-Security-Policy", "Strict-Transport-Security", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy", "Vary", "Content-Encoding"}

const maxBody = 4 << 20

// capture logs every row change. The function belongs to the owner of the
// database, so it works whatever rights the service has.
const capture = `
CREATE SCHEMA ferry_trace;
CREATE TABLE ferry_trace.changes (n bigint GENERATED ALWAYS AS IDENTITY, tbl text NOT NULL, op text NOT NULL, old jsonb, new jsonb);
CREATE FUNCTION ferry_trace.log() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET timezone = 'UTC' SET search_path = pg_catalog AS $$
BEGIN
	IF TG_LEVEL = 'STATEMENT' THEN
		INSERT INTO ferry_trace.changes (tbl, op) VALUES (TG_TABLE_SCHEMA || '.' || TG_TABLE_NAME, TG_OP);
	ELSE
		INSERT INTO ferry_trace.changes (tbl, op, old, new) VALUES (TG_TABLE_SCHEMA || '.' || TG_TABLE_NAME, TG_OP, to_jsonb(OLD), to_jsonb(NEW));
	END IF;
	RETURN NULL;
END $$;
DO $$
DECLARE t regclass;
BEGIN
	FOR t IN SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'ferry_trace') AND n.nspname NOT LIKE 'pg\_%'
	LOOP
		EXECUTE format('CREATE TRIGGER zzz_ferry_trace AFTER INSERT OR UPDATE OR DELETE ON %s FOR EACH ROW EXECUTE FUNCTION ferry_trace.log()', t);
		EXECUTE format('CREATE TRIGGER zzz_ferry_trace_all AFTER TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION ferry_trace.log()', t);
	END LOOP;
END $$;`

// Prepare makes a fresh sandbox database log its changes. Call it after the
// schema and the starting rows are loaded.
func Prepare(ctx context.Context, db *pgxpool.Pool) error {
	if _, err := db.Exec(ctx, capture); err != nil {
		return fmt.Errorf("prepare the database for tracing: %w", err)
	}
	return nil
}

// Run sends the requests one after another. db may be nil for a service
// without a database.
func Run(ctx context.Context, base string, db *pgxpool.Pool, reqs []replay.Request) (Trace, error) {
	return Each(ctx, base, db, reqs, func(int, Step) error { return nil })
}

// Each is Run, and calls after when a request is done. An error from it ends the
// run.
func Each(ctx context.Context, base string, db *pgxpool.Pool, reqs []replay.Request, after func(i int, s Step) error) (Trace, error) {
	tr := Trace{Started: time.Now().UTC(), Steps: make([]Step, 0, len(reqs))}
	client := replay.NewTransport()
	defer client.CloseIdleConnections()
	for i, q := range reqs {
		time.Sleep(2 * time.Millisecond) // so that no two requests share a timestamp
		s, err := send(ctx, client, base, fill(q, tr.Steps))
		if err != nil {
			return tr, fmt.Errorf("request %d: %w", i+1, err)
		}
		if db != nil {
			if s.Rows, err = changes(ctx, db); err != nil {
				return tr, fmt.Errorf("read the changed rows after request %d: %w", i+1, err)
			}
		}
		tr.Steps = append(tr.Steps, s)
		if err := after(i, s); err != nil {
			return tr, err
		}
	}
	return tr, nil
}

func send(ctx context.Context, client *http.Transport, base string, q replay.Request) (Step, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, replay.Timeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, q.Method, strings.TrimSuffix(base, "/")+q.Path, bytes.NewReader(q.Body))
	if err != nil {
		return Step{}, err
	}
	for k, v := range q.Header {
		r.Header.Set(k, v)
	}
	res, err := client.RoundTrip(r)
	if err != nil {
		return Step{Failed: true}, parent.Err() // no answer is a result, unless we were told to stop
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		return Step{Failed: true}, parent.Err()
	}
	s := Step{Status: res.StatusCode, Body: b, Header: map[string]string{}}
	for _, h := range headers {
		if v := res.Header.Values(h); len(v) > 0 {
			s.Header[h] = text(strings.Join(v, "\n"))
		}
	}
	return s, nil
}

// changes returns and clears the log. A service may still be writing after it
// answered, so this waits until its transactions are done.
func changes(ctx context.Context, db *pgxpool.Pool) (map[string][]Row, error) {
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
		var busy bool
		if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database()
			AND pid <> pg_backend_pid() AND backend_type = 'client backend' AND state <> 'idle')`).Scan(&busy); err != nil {
			return nil, err
		}
		if !busy {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Millisecond):
		}
	}
	rows, err := db.Query(ctx, `WITH d AS (DELETE FROM ferry_trace.changes RETURNING *) SELECT tbl, op, old, new FROM d ORDER BY n`)
	if err != nil {
		return nil, err
	}
	var tbl string
	var row Row
	out := map[string][]Row{}
	_, err = pgx.ForEachRow(rows, []any{&tbl, &row.Op, &row.Old, &row.New}, func() error {
		out[tbl] = append(out[tbl], Row{Op: row.Op, Old: slices.Clone(row.Old), New: slices.Clone(row.New)})
		return nil
	})
	if len(out) == 0 {
		return nil, err
	}
	return out, err
}

// earlier finds references such as {{3.body.id}}, the id in the answer to the
// third request. They let a list of requests use IDs that are made up on the way.
var earlier = regexp.MustCompile(`\{\{(\d{1,6})\.([^{}]{1,200})\}\}`)

func fill(q replay.Request, done []Step) replay.Request {
	put := func(s string) string {
		return earlier.ReplaceAllStringFunc(s, func(m string) string {
			p := earlier.FindStringSubmatch(m)
			n, _ := strconv.Atoi(p[1])
			if n < 1 || n > len(done) {
				return m
			}
			switch v := at(done[n-1].value(), strings.Split(p[2], ".")).(type) {
			case string:
				return v
			case json.Number:
				return v.String()
			}
			return m // left as it is, so both services get the same odd request
		})
	}
	out := replay.Request{Method: q.Method, Path: put(q.Path), Header: map[string]string{}, Body: q.Body}
	for k, v := range q.Header {
		out.Header[k] = put(v)
	}
	if utf8.Valid(q.Body) {
		out.Body = []byte(put(string(q.Body)))
	}
	return out
}

func at(v any, path []string) any {
	for _, k := range path {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(x) {
				return nil
			}
			v = x[i]
		default:
			return nil
		}
	}
	return v
}

// At looks up a part of a step, by the path of a difference.
func (s Step) At(path []string) any { return at(s.tree(), path) }

// tree is value with the content of sign-in tokens in place of their text. Two
// tokens from the same second are equal by chance, and the text alone doesn't
// say whether the role or the lifetime is right.
func (s Step) tree() any { return openTokens(s.value()) }

var token = regexp.MustCompile(`^(eyJ[\w-]+)\.(eyJ[\w-]+)\.([\w-]+)$`)

func openTokens(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k := range x {
			x[k] = openTokens(x[k])
		}
	case []any:
		for i := range x {
			x[i] = openTokens(x[i])
		}
	case string:
		m := token.FindStringSubmatch(x)
		if m == nil {
			return v
		}
		out := map[string]any{"signature": fmt.Sprintf("%d characters", len(m[3]))}
		for i, name := range []string{"header", "claims"} {
			b, err := base64.RawURLEncoding.DecodeString(m[i+1])
			if err != nil {
				return v
			}
			if out[name], err = compare.Parse(b); err != nil {
				return v
			}
		}
		if c, ok := out["claims"].(map[string]any); ok {
			from, ok1 := c["iat"].(json.Number)
			to, ok2 := c["exp"].(json.Number)
			a, err1 := from.Int64()
			b, err2 := to.Int64()
			if ok1 && ok2 && err1 == nil && err2 == nil {
				out["seconds valid"] = json.Number(strconv.FormatInt(b-a, 10))
			}
		}
		return out
	}
	return v
}

// value turns a step into one tree, so that a single comparison covers the
// status, headers, body and rows.
func (s Step) value() any {
	if s.Failed {
		return map[string]any{"answer": "none"}
	}
	h := map[string]any{}
	for k, v := range s.Header {
		h[k] = v
		if k == "Set-Cookie" {
			h[k] = cookies(v)
		}
	}
	rows := map[string]any{}
	for t, rs := range s.Rows {
		var l []any
		for _, r := range rs {
			m := map[string]any{"op": r.Op}
			for k, raw := range map[string]json.RawMessage{"old": r.Old, "new": r.New} {
				if v, err := compare.Parse(raw); err == nil && v != nil {
					m[k] = fullTimes(v)
				}
			}
			l = append(l, m)
		}
		rows[t] = l
	}
	var body any
	if v, err := compare.Parse(halves(s.Body)); err == nil {
		body = v
	} else {
		body = map[string]any{"text": string(s.Body)}
	}
	return map[string]any{"status": json.Number(strconv.Itoa(s.Status)), "header": h, "body": body, "rows": rows}
}

// cookies takes cookies apart, so that a new expiry time doesn't hide a missing
// HttpOnly.
func cookies(lines string) any {
	var out []any
	for _, l := range strings.Split(lines, "\n") {
		m := map[string]any{}
		for i, p := range strings.Split(l, ";") {
			k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
			if i == 0 {
				m["name"], m["value"] = k, v
			} else {
				m[strings.ToLower(k)] = v
			}
		}
		out = append(out, m)
	}
	return out
}

// half is an escaped UTF-16 unit that may lack its other half. JavaScript
// writes such text if it cuts an emoji in two. Go would read any of them as
// U+FFFD, and different texts would look the same.
var half = regexp.MustCompile(`\\\\|\\u[dD][89abAB][0-9a-fA-F]{2}\\u[dD][c-fC-F][0-9a-fA-F]{2}|\\u[dD][89a-fA-F][0-9a-fA-F]{2}`)

func halves(b []byte) []byte {
	if !bytes.Contains(b, []byte(`\u`)) {
		return b
	}
	return half.ReplaceAllFunc(b, func(m []byte) []byte {
		if len(m) != 6 {
			return m
		}
		return []byte("(half " + strings.ToLower(string(m[2:])) + ")")
	})
}

// dbTime is how PostgreSQL writes a time column in JSON. A text column with a
// time from JavaScript ends in Z and isn't matched.
var dbTime = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(\.\d+)?(\+00:00)?$`)

// fullTimes writes database times with all six decimals. PostgreSQL drops
// trailing zeros, so the format of a correct column would seem to change.
func fullTimes(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k := range x {
			x[k] = fullTimes(x[k])
		}
	case string:
		if m := dbTime.FindStringSubmatch(x); m != nil {
			return m[1] + (m[2] + ".000000"[len(m[2]):])[:7] + m[3]
		}
	}
	return v
}

// Volatile is what changes by itself in one step.
type Volatile struct {
	// Form paths keep their type and format. Unstable paths don't even keep
	// that, so they can't be compared, and people have to be told.
	Form     [][]string `json:"form,omitempty"`
	Unstable [][]string `json:"unstable,omitempty"`
	// Links repeat an earlier value. Fresh paths never do.
	Links []Link     `json:"links,omitempty"`
	Fresh [][]string `json:"fresh,omitempty"`
}

// Learn compares traces of the same service with each other. The traces should
// start at different times, or timestamps look as if they never change.
func Learn(ts []Trace) ([]Volatile, error) {
	if len(ts) < 2 {
		return nil, fmt.Errorf("need at least two runs to learn what changes by itself")
	}
	out := make([]Volatile, len(ts[0].Steps))
	for i := range out {
		for _, t := range ts[1:] {
			if len(t.Steps) != len(out) {
				return nil, fmt.Errorf("the runs have a different number of steps")
			}
			a, b := ts[0].Steps[i].tree(), t.Steps[i].tree()
			for _, d := range compare.Values(a, b, compare.Fields{}) {
				if !has(out[i].Form, d.Path) {
					out[i].Form = append(out[i].Form, d.Path)
				}
			}
		}
		for _, t := range ts[1:] {
			later := t.Started.Sub(ts[0].Started)
			for _, d := range compare.Values(ts[0].Steps[i].tree(), t.Steps[i].tree(), compare.Fields{Form: out[i].Form, Later: later}) {
				if !has(out[i].Unstable, d.Path) {
					out[i].Unstable = append(out[i].Unstable, d.Path)
				}
			}
		}
		out[i].Form = slices.DeleteFunc(out[i].Form, func(p []string) bool { return has(out[i].Unstable, p) })
	}
	learnLinks(ts, out)
	return out, nil
}

func has(list [][]string, p []string) bool {
	return slices.ContainsFunc(list, func(q []string) bool { return slices.Equal(p, q) })
}

// Compare lists the differences for each step. An empty list is a match.
func Compare(old, candidate Trace, v []Volatile) ([][]compare.Difference, error) {
	if len(old.Steps) != len(candidate.Steps) || len(v) != len(old.Steps) {
		return nil, fmt.Errorf("the runs have a different number of steps")
	}
	out := make([][]compare.Difference, len(v))
	for i := range v {
		out[i] = compare.Values(old.Steps[i].tree(), candidate.Steps[i].tree(),
			compare.Fields{Form: v[i].Form, Ignore: v[i].Unstable, Later: candidate.Started.Sub(old.Started)})
	}
	checkLinks(candidate, v, out)
	return out, nil
}

// Again sends some of the requests once more, after a full run whose answers
// were done. References to earlier answers still work.
func Again(ctx context.Context, base string, reqs []replay.Request, done []Step, which []int) ([]Step, error) {
	client := replay.NewTransport()
	defer client.CloseIdleConnections()
	var out []Step
	for _, i := range which {
		s, err := send(ctx, client, base, fill(reqs[i], done[:i]))
		if err != nil {
			return out, err
		}
		out = append(out, s)
	}
	return out, nil
}

// Filled is a request with its references to earlier answers replaced.
func Filled(q replay.Request, done []Step) replay.Request { return fill(q, done) }

// Same compares two answers without rows.
func Same(a, b Step, v Volatile) []compare.Difference {
	return compare.Values(a.tree(), b.tree(), compare.Fields{Form: v.Form, Ignore: v.Unstable})
}

// text returns a header that isn't UTF-8 as Latin-1, which Node.js writes. Saved
// as it is, JSON would replace those bytes, and equal answers would differ.
func text(v string) string {
	if utf8.ValidString(v) {
		return v
	}
	r := make([]rune, len(v))
	for i := range len(v) {
		r[i] = rune(v[i])
	}
	return string(r)
}
