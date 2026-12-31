package main

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	agentsOnly = problem{status: http.StatusForbidden, title: "agents only"}
	statuses   = []string{"open", "waiting", "closed"}
	ticket     = []field{
		{"title", &schema{types: []string{"string"}, shortest: 3, longest: limit(120)}},
		{"body", &schema{types: []string{"string", "null"}, longest: limit(2000)}},
		{"priority", &schema{types: []string{"string"}, enum: []string{"low", "normal", "high"}}},
		{"labels", &schema{types: []string{"array"}, longest: limit(5), items: &schema{types: []string{"string"}, pattern: regexp.MustCompile(`^[a-z]{1,12}$`)}}},
		{"due", &schema{types: []string{"string", "null"}, date: true}},
		{"cost", &schema{types: []string{"number", "null"}, min: limit(0.0), max: limit(99999.0)}},
	}
	newTicket = &schema{types: []string{"object"}, required: []string{"title"}, strip: true, fields: ticket}
	changes   = &schema{types: []string{"object"}, required: []string{"version"}, fewest: 2, strip: true, fields: append(ticket[:len(ticket):len(ticket)],
		field{"status", &schema{types: []string{"string"}, enum: statuses}},
		field{"version", &schema{types: []string{"integer"}}})}
	newComment = &schema{types: []string{"object"}, required: []string{"text"}, fields: []field{
		{"text", &schema{types: []string{"string"}, shortest: 1, longest: limit(1000)}},
		{"close", &schema{types: []string{"boolean"}}},
	}}
	listQuery = &schema{types: []string{"object"}, fields: []field{
		{"status", &schema{types: []string{"string"}, enum: statuses}},
		{"q", &schema{types: []string{"string"}, longest: limit(50)}},
		{"mine", &schema{types: []string{"boolean"}, fallback: false}},
		{"after", &schema{types: []string{"integer"}}},
		{"limit", &schema{types: []string{"integer"}, min: limit(1.0), max: limit(100.0), fallback: 20.0}},
		{"sort", &schema{types: []string{"string"}, enum: []string{"new", "due"}, fallback: "new"}},
	}}
)

// stamp is written like toISOString: always three decimals, the rest is cut.
type stamp time.Time

func (t stamp) MarshalJSON() ([]byte, error) {
	return []byte(time.Time(t).UTC().Truncate(time.Millisecond).Format(`"2006-01-02T15:04:05.000Z"`)), nil
}

type summary struct {
	ID       int64           `json:"id"`
	Ref      string          `json:"ref"`
	Title    string          `json:"title"`
	Priority string          `json:"priority"`
	Status   string          `json:"status"`
	Labels   json.RawMessage `json:"labels"`
	Due      *string         `json:"due"`
	Cost     *string         `json:"cost"`
	Version  int             `json:"version"`
	Created  stamp           `json:"createdAt"`
	Updated  stamp           `json:"updatedAt"`
}

const summaryColumns = `t.id, t.ref::text, t.title, t.priority::text, t.status::text, t.labels, t.due::text, t.cost::text, t.version, t.created_at, t.updated_at`

func (s *summary) places() []any {
	return []any{&s.ID, &s.Ref, &s.Title, &s.Priority, &s.Status, &s.Labels, &s.Due, &s.Cost, &s.Version, (*time.Time)(&s.Created), (*time.Time)(&s.Updated)}
}

type full struct {
	summary
	AuthorID int     `json:"authorId"`
	Body     *string `json:"body"`
}

const fullColumns = summaryColumns + `, t.author_id, t.body`

func (f *full) places() []any { return append(f.summary.places(), &f.AuthorID, &f.Body) }

type name struct {
	Name string `json:"name"`
}

type remark struct {
	ID       int64  `json:"id"`
	TicketID int64  `json:"ticketId,omitempty"`
	AuthorID int    `json:"authorId,omitempty"`
	Text     string `json:"text"`
	Created  stamp  `json:"createdAt"`
	Author   *name  `json:"author,omitempty"`
}

type detail struct {
	full
	Author struct {
		ID int `json:"id"`
		name
	} `json:"author"`
	Comments []remark `json:"comments"`
}

// arguments collects the values of a query.
type arguments []any

func (a *arguments) add(v any) string {
	*a = append(*a, v)
	return "$" + strconv.Itoa(len(*a))
}

func (a *app) list(r *request) error {
	q, args, where := r.query.m, arguments{}, []string{"true"}
	if v, ok := q["status"]; ok {
		where = append(where, `t.status = `+args.add(v)+`::status`)
	}
	if v, _ := q["q"].(string); v != "" {
		p := args.add("%" + v + "%")
		where = append(where, `(t.title ILIKE `+p+` OR t.body ILIKE `+p+`)`)
	}
	if q["mine"] == true || r.person.Role == "user" {
		where = append(where, `t.author_id = `+args.add(r.person.ID))
	}
	if v, ok := q["after"]; ok {
		where = append(where, `t.id < `+args.add(number(v))+`::bigint`)
	}
	order := `t.id DESC`
	if q["sort"] == "due" {
		order = `t.due ASC, t.id DESC`
	}
	most := q["limit"].(float64)
	type row struct {
		summary
		Author   string `json:"author"`
		Comments int    `json:"comments"`
	}
	rows, _ := a.db.Query(r.Context(), `SELECT `+summaryColumns+`, p.name, (SELECT count(*) FROM comments c WHERE c.ticket_id = t.id)
		FROM tickets t JOIN people p ON p.id = t.author_id WHERE `+strings.Join(where, " AND ")+` ORDER BY `+order+` LIMIT `+args.add(number(most+1))+`::bigint`, args...)
	found, err := pgx.CollectRows(rows, func(c pgx.CollectableRow) (t row, err error) {
		return t, c.Scan(append(t.places(), &t.Author, &t.Comments)...)
	})
	if err != nil {
		return err
	}
	var next *int64
	if n := int(most); len(found) > n {
		if found = found[:n]; q["sort"] == "new" {
			next = &found[n-1].ID
		}
	}
	if found == nil {
		found = []row{}
	}
	sendJSON(r.w, http.StatusOK, contentType, map[string]any{"tickets": found, "next": next})
	return nil
}

func (a *app) stats(r *request) error {
	if !r.person.agent() {
		return agentsOnly
	}
	type stat struct {
		Tickets int64   `json:"tickets"`
		Cost    *string `json:"cost"`
		Late    int64   `json:"late"`
	}
	stats := map[string]stat{}
	var priority string
	var s stat
	rows, _ := a.db.Query(r.Context(), `SELECT priority::text, count(*), sum(cost)::text, count(*) FILTER (WHERE due < '2026-06-01') FROM tickets GROUP BY tickets.priority`)
	if _, err := pgx.ForEachRow(rows, []any{&priority, &s.Tickets, &s.Cost, &s.Late}, func() error {
		stats[priority] = s
		return nil
	}); err != nil {
		return err
	}
	sendJSON(r.w, http.StatusOK, contentType, stats)
	return nil
}

// written returns the columns that a client gave a value for.
func written(in map[string]any, args *arguments) (columns, values []string) {
	for _, f := range changes.fields {
		v, ok := in[f.name]
		if !ok || f.name == "version" {
			continue
		}
		if x, ok := v.(float64); ok {
			v = fixed(x)
		}
		columns, values = append(columns, f.name), append(values, args.add(v))
	}
	return columns, values
}

// fixed is toFixed(2), which rounds an exact half up.
func fixed(x float64) string {
	if math.IsInf(x, 0) {
		return numberText(x)
	}
	r := new(big.Rat).SetFloat64(x)
	r.Mul(r, big.NewRat(100, 1)).Add(r, big.NewRat(1, 2))
	n := new(big.Int).Quo(r.Num(), r.Denom())
	return new(big.Rat).SetFrac(n, big.NewInt(100)).FloatString(2)
}

func (a *app) create(r *request) error {
	args := arguments{r.person.ID}
	columns, values := written(r.body.(*object).m, &args)
	var made full
	// Plan each insert with its values, as the pg package does. A shared plan would
	// take the next id before it finds that a number is too large.
	err := a.db.QueryRow(r.Context(), `INSERT INTO tickets AS t (author_id, `+strings.Join(columns, ", ")+`) VALUES ($1, `+strings.Join(values, ", ")+`) RETURNING `+fullColumns,
		append([]any{pgx.QueryExecModeCacheDescribe}, args...)...).Scan(made.places()...)
	if err != nil {
		return err
	}
	r.w.Header().Set("Location", "/v1/tickets/"+strconv.FormatInt(made.ID, 10))
	sendJSON(r.w, http.StatusCreated, contentType, made)
	return nil
}

func missing(r *request) error {
	return problem{http.StatusNotFound, "no such ticket", map[string]any{"id": r.params.m["id"]}}
}

// visible reads a ticket that the person may see.
func (a *app) visible(r *request) (d detail, err error) {
	id := number(r.params.m["id"])
	err = a.db.QueryRow(r.Context(), `SELECT `+fullColumns+`, p.id, p.name FROM tickets t JOIN people p ON p.id = t.author_id WHERE t.id = $1::bigint`, id).
		Scan(append(d.places(), &d.Author.ID, &d.Author.Name)...)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && r.person.Role == "user" && d.AuthorID != r.person.ID {
		return d, missing(r)
	}
	if err != nil {
		return d, err
	}
	rows, _ := a.db.Query(r.Context(), `SELECT c.id, c.text, c.created_at, p.name FROM comments c JOIN people p ON p.id = c.author_id WHERE c.ticket_id = $1 ORDER BY c.id`, d.ID)
	d.Comments, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (c remark, err error) {
		c.Author = &name{}
		return c, row.Scan(&c.ID, &c.Text, (*time.Time)(&c.Created), &c.Author.Name)
	})
	if d.Comments == nil {
		d.Comments = []remark{}
	}
	return d, err
}

func (a *app) get(r *request) error {
	found, err := a.visible(r)
	if err != nil {
		return err
	}
	tag := `"v` + strconv.Itoa(found.Version) + `"`
	r.w.Header().Set("Etag", tag)
	if strings.Join(r.Header.Values("If-None-Match"), ", ") == tag {
		r.w.WriteHeader(http.StatusNotModified)
		return nil
	}
	sendJSON(r.w, http.StatusOK, contentType, found)
	return nil
}

func (a *app) change(r *request) error {
	in := r.body.(*object).m
	old, err := a.visible(r)
	if err != nil {
		return err
	}
	status, ok := in["status"]
	if old.Status == "closed" && !ok {
		return problem{status: http.StatusConflict, title: "ticket is closed"}
	}
	if ok && status != "" && !r.person.agent() {
		return agentsOnly
	}
	args := arguments{old.ID, number(in["version"]), time.Now().UTC().Truncate(time.Millisecond)}
	set := `updated_at = $3, version = t.version + 1`
	columns, values := written(in, &args)
	for i, c := range columns {
		set += `, ` + c + ` = ` + values[i]
	}
	var now full
	err = a.db.QueryRow(r.Context(), `UPDATE tickets t SET `+set+` WHERE t.id = $1 AND t.version = $2::int RETURNING `+fullColumns, args...).Scan(now.places()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return problem{http.StatusConflict, "ticket has changed", map[string]any{"version": old.Version}}
	}
	if err != nil {
		return err
	}
	sendJSON(r.w, http.StatusOK, contentType, now)
	return nil
}

func (a *app) comment(r *request) error {
	in, ctx := r.body.(*object).m, r.Context()
	t, err := a.visible(r)
	if err != nil {
		return err
	}
	var made remark
	err = pgx.BeginFunc(ctx, a.db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO comments (ticket_id, author_id, text) VALUES ($1, $2, $3) RETURNING id, ticket_id, author_id, text, created_at`, t.ID, r.person.ID, in["text"]).
			Scan(&made.ID, &made.TicketID, &made.AuthorID, &made.Text, (*time.Time)(&made.Created))
		if err != nil || in["close"] != true {
			return err
		}
		done, err := tx.Exec(ctx, `UPDATE tickets SET status = 'closed', version = $2, updated_at = $3 WHERE id = $1 AND status IN ('open', 'waiting')`, t.ID, t.Version+1, time.Now().UTC().Truncate(time.Millisecond))
		if err == nil && done.RowsAffected() == 0 {
			return problem{status: http.StatusConflict, title: "already closed"}
		}
		return err
	})
	if err != nil {
		return err
	}
	sendJSON(r.w, http.StatusCreated, contentType, made)
	return nil
}

func (a *app) remove(r *request) error {
	if !r.person.agent() {
		return agentsOnly
	}
	done, err := a.db.Exec(r.Context(), `DELETE FROM tickets WHERE id = $1::bigint AND body IS NULL`, number(r.params.m["id"]))
	if err != nil {
		return err
	}
	if done.RowsAffected() == 0 {
		return missing(r)
	}
	r.w.WriteHeader(http.StatusNoContent)
	return nil
}
