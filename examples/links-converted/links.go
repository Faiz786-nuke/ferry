package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var newLink = &schema{types: []string{"object"}, required: []string{"code", "url"}, strip: true, fields: []field{
	{"code", &schema{types: []string{"string"}, shortest: 2, longest: limit(20), pattern: regexp.MustCompile(`^[a-z0-9-]+$`)}},
	{"url", &schema{types: []string{"string"}, longest: limit(500)}},
	{"weight", &schema{types: []string{"number", "null"}, min: limit(0.0), below: limit(1000.0)}},
	{"active", &schema{types: []string{"boolean"}, fallback: true}},
	{"options", &schema{types: []string{"object"}}},
	{"tags", &schema{types: []string{"array"}, longest: limit(3), unique: true, items: &schema{types: []string{"string"}, shortest: 1, longest: limit(30)}}},
}}

var listQuery = &schema{types: []string{"object"}, fields: []field{
	{"tag", &schema{types: []string{"string"}}},
	{"search", &schema{types: []string{"string"}}},
	{"limit", &schema{types: []string{"integer"}, min: limit(1.0), max: limit(50.0), fallback: 10.0}},
	{"page", &schema{types: []string{"integer"}, min: limit(1.0), fallback: 1.0}},
	{"active", &schema{types: []string{"boolean"}}},
}}

type link struct {
	ID      int             `json:"id"`
	Code    string          `json:"code"`
	URL     string          `json:"url"`
	Clicks  int64           `json:"clicks"`
	Weight  *float64        `json:"weight"`
	Active  bool            `json:"active"`
	Tags    []string        `json:"tags"`
	Options json.RawMessage `json:"options"`
}

const columns = `id, code, url, clicks, weight::float8, active, options`

func scan(row pgx.CollectableRow) (l link, err error) {
	l.Tags = []string{}
	if err := row.Scan(&l.ID, &l.Code, &l.URL, &l.Clicks, &l.Weight, &l.Active, &l.Options); err != nil {
		return l, err
	}
	options, err := parseJSON(l.Options) // the database writes 1e21 and 1e-7 in full, JavaScript doesn't
	l.Options = json.RawMessage(stringify(options))
	return l, err
}

// queries can be the pool or a transaction.
type queries interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// broken repeats what the old service tells its clients when a query fails: the
// query, as its database package wrote it, and the reason.
func broken(err error, sql string) error {
	var pg *pgconn.PgError
	var away *pgconn.ConnectError
	if errors.As(err, &pg) && !errors.As(err, &away) {
		return failure{http.StatusInternalServerError, pg.Code, sql + " - " + pg.Message}
	}
	return err
}

func (a *app) health(r *request) error {
	sendJSON(r.w, http.StatusOK, contentType, map[string]string{"status": "up"})
	return nil
}

func addTags(ctx context.Context, q queries, links []link) error {
	at, ids := map[int]int{}, []int{}
	for i, l := range links {
		at[l.ID] = i
		ids = append(ids, l.ID)
	}
	rows, err := q.Query(ctx, `SELECT link_id, name FROM tags WHERE link_id = ANY($1) ORDER BY name`, ids)
	if err != nil {
		return err
	}
	var id int
	var name string
	_, err = pgx.ForEachRow(rows, []any{&id, &name}, func() error {
		l := &links[at[id]]
		l.Tags = append(l.Tags, name)
		return nil
	})
	return err
}

func one(ctx context.Context, q queries, id any) (link, error) {
	rows, _ := q.Query(ctx, `SELECT `+columns+` FROM links WHERE id = $1`, id)
	links, err := pgx.CollectRows(rows, scan)
	if err != nil {
		return link{}, broken(err, `select * from "links" where "id" = $1 limit $2`)
	}
	if len(links) == 0 {
		return link{}, failure{status: http.StatusNotFound, message: "No such link"}
	}
	err = addTags(ctx, q, links)
	return links[0], err
}

func (a *app) list(r *request) error {
	q := r.query.m
	var where []string // like Knex writes it
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if tag, _ := q["tag"].(string); tag != "" {
		where = append(where, `"id" in (select "link_id" from "tags" where "name" = `+arg(tag)+`)`)
	}
	if search, _ := q["search"].(string); search != "" {
		where = append(where, `"url" ilike `+arg("%"+search+"%"))
	}
	if active, ok := q["active"]; ok {
		where = append(where, `"active" = `+arg(active))
	}
	from := ` from "links"`
	if len(where) > 0 {
		from += " where " + strings.Join(where, " and ")
	}
	ctx := r.Context()
	count := `select count(*)` + from
	rows, _ := a.db.Query(ctx, count, args...)
	total, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int64])
	if err != nil {
		return broken(err, count)
	}
	most := q["limit"].(float64)
	page := from + ` order by "clicks" desc, "id" asc`
	if n := leading(most); n != "" {
		page += ` limit ` + arg(n) + `::bigint`
	}
	if n := leading((q["page"].(float64) - 1) * most); n != "" && n != "0" {
		page += ` offset ` + arg(n) + `::bigint`
	}
	rows, _ = a.db.Query(ctx, `select `+columns+page, args...)
	links, err := pgx.CollectRows(rows, scan)
	if err != nil {
		return broken(err, strings.ReplaceAll(`select *`+page, `::bigint`, ""))
	}
	if err := addTags(ctx, a.db, links); err != nil {
		return err
	}
	if links == nil {
		links = []link{}
	}
	sendJSON(r.w, http.StatusOK, contentType, struct {
		Total int64  `json:"total"`
		Links []link `json:"links"`
	}{total, links})
	return nil
}

// leading is parseInt, which Knex uses for LIMIT and OFFSET: it reads 1e+31 as 1
// and finds no number in Infinity, which leaves the limit out.
func leading(x float64) string {
	s := numberText(x)
	if i := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		return s[:i]
	}
	return s
}

func (a *app) create(r *request) error {
	in, ctx := r.body.(*object).m, r.Context()
	var names, places []string
	var args []any
	for _, name := range []string{"active", "code", "options", "url", "weight"} {
		v, ok := in[name]
		if !ok {
			continue
		}
		switch x := v.(type) {
		case *object:
			v = stringify(x)
			if x.half {
				v = `"\ud83d"` // the database refuses halves, and says so
			}
		case float64:
			v = numberText(x)
		}
		args = append(args, v)
		names, places = append(names, `"`+name+`"`), append(places, "$"+strconv.Itoa(len(args)))
	}
	insert := `insert into "links" (` + strings.Join(names, ", ") + `) values (` + strings.Join(places, ", ") + `) returning "id"`
	var made link
	err := pgx.BeginFunc(ctx, a.db, func(tx pgx.Tx) error {
		// Plan each insert with its values, as the pg package does. A shared plan would
		// take the next id before it finds that a number is too large.
		rows, _ := tx.Query(ctx, insert, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...)
		id, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int])
		if err != nil {
			return broken(err, insert)
		}
		tags, _ := in["tags"].([]any)
		if len(tags) > 0 {
			var sql []string
			args := []any{}
			for i, t := range tags {
				sql = append(sql, fmt.Sprintf("($%d, $%d)", 2*i+1, 2*i+2))
				args = append(args, id, t)
			}
			add := `insert into "tags" ("link_id", "name") values ` + strings.Join(sql, ", ")
			if _, err := tx.Exec(ctx, add, args...); err != nil {
				return broken(err, add)
			}
		}
		made, err = one(ctx, tx, id)
		return err
	})
	var f failure
	if errors.As(err, &f) && f.code == "23505" {
		sendJSON(r.w, http.StatusConflict, contentType, map[string]any{"error": "code is taken", "code": in["code"]})
		return nil
	}
	if err != nil {
		return err
	}
	r.w.Header().Set("Location", "/links/"+strconv.Itoa(made.ID))
	sendJSON(r.w, http.StatusCreated, contentType, made)
	return nil
}

func (a *app) get(r *request) error {
	l, err := one(r.Context(), a.db, numberText(r.params.m["id"].(float64)))
	if err != nil {
		return err
	}
	sendJSON(r.w, http.StatusOK, contentType, l)
	return nil
}

func (a *app) remove(r *request) error {
	done, err := a.db.Exec(r.Context(), `DELETE FROM links WHERE id = $1`, numberText(r.params.m["id"].(float64))) // it can be Infinity
	if err != nil {
		return broken(err, `delete from "links" where "id" = $1`)
	}
	if done.RowsAffected() == 0 {
		return failure{status: http.StatusNotFound, message: "No such link"}
	}
	r.w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *app) follow(r *request) error {
	rows, _ := a.db.Query(r.Context(), `UPDATE links SET clicks = clicks + 1 WHERE code = $1 AND active RETURNING url`, r.id)
	urls, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return broken(err, `update "links" set "clicks" = "clicks" + $1 where "code" = $2 and "active" = $3 returning "url"`)
	}
	if len(urls) == 0 {
		return errNotFound
	}
	header, ok := latin1(urls[0])
	if !ok {
		return failure{http.StatusInternalServerError, "ERR_INVALID_CHAR", `Invalid character in header content ["location"]`}
	}
	r.w.Header().Set("Location", header)
	r.w.WriteHeader(http.StatusFound)
	return nil
}

// latin1 writes a header value with one byte for each character, like Node.js.
func latin1(s string) (string, bool) {
	var b []byte
	for _, r := range s {
		if r < 0x20 && r != '\t' || r == 0x7f || r > 0xff {
			return "", false
		}
		b = append(b, byte(r&0xff))
	}
	return string(b), true
}
