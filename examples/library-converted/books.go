package main

import (
	"context"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const pageSize = 5

var (
	newBook = []field{
		required("isbn", matches(regexp.MustCompile(`^\d{13}$`))),
		required("title", isString, length("isLength", 1, 200)),
		required("author", isString, length("isLength", 2, 80)),
		optional("copies", isInt, atLeast(0), atMost(100)),
		required("price", isPrice, atLeast(0), atMost(9999)),
		optional("published", isDate),
		{name: "topics", optional: true, each: 2, rules: []rule{isArray, fewItems(4), isString, length("maxLength", 0, 20)}},
	}
	changedBook = []field{
		optional("title", isString, length("isLength", 1, 200)),
		optional("copies", isInt, atLeast(0), atMost(100)),
		optional("price", isPrice, atLeast(0), atMost(9999)),
	}
	bookQuery = []field{
		optional("search", isString),
		optional("topic", isString),
		optional("page", isInt, atLeast(1)),
		optional("sort", oneOf("title", "price")),
		optional("free"),
	}
)

// known is the answer for errors that Prisma has a code for. The others get the
// general answer.
func known(err error) error {
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return err
	}
	if pg.Code == "23505" {
		return failure{http.StatusConflict, map[string]any{"message": "Already exists"}}
	}
	return failure{http.StatusInternalServerError, map[string]any{"message": "Database error"}}
}

var (
	errUnknownValue = errors.New("a value that Prisma refuses")
	errTooLarge     = failure{http.StatusInternalServerError, map[string]any{"message": "Database error"}}
)

// whole returns a number for an integer column. Prisma has two answers for
// numbers that don't fit.
func whole(x float64) (int, error) {
	switch {
	case math.Abs(x) >= 1<<63:
		return 0, errUnknownValue
	case x > math.MaxInt32 || x < math.MinInt32:
		return 0, errTooLarge
	}
	return int(x), nil
}

// stamp is written like toISOString: always three decimals.
type stamp time.Time

func (t stamp) MarshalJSON() ([]byte, error) {
	return []byte(time.Time(t).UTC().Truncate(time.Millisecond).Format(`"2006-01-02T15:04:05.000Z"`)), nil
}

func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

type book struct {
	ID        int      `json:"id"`
	ISBN      string   `json:"isbn"`
	Title     string   `json:"title"`
	Copies    int      `json:"copies"`
	Price     string   `json:"price"`
	Topics    []string `json:"topics"`
	Created   stamp    `json:"createdAt"`
	Author    string   `json:"author"`
	Published *string  `json:"published"`
	Available int      `json:"available"`
}

const bookColumns = `b.id, b.isbn, b.title, b.copies, trim_scale(b.price)::text, b.topics, b."createdAt", a.name, b.published::text,
	greatest(0, b.copies - (SELECT count(*) FROM "Loan" l WHERE l."bookId" = b.id AND l."returnedAt" IS NULL)::int)`

const bookTables = ` FROM "Book" b JOIN "Author" a ON a.id = b."authorId"`

func scanBook(row pgx.CollectableRow) (b book, err error) {
	err = row.Scan(&b.ID, &b.ISBN, &b.Title, &b.Copies, &b.Price, &b.Topics, (*time.Time)(&b.Created), &b.Author, &b.Published, &b.Available)
	if b.Topics == nil {
		b.Topics = []string{}
	}
	return b, err
}

// queries can be the pool or a transaction.
type queries interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func oneBook(ctx context.Context, q queries, id int) (book, error) {
	rows, _ := q.Query(ctx, `SELECT `+bookColumns+bookTables+` WHERE b.id = $1 AND b."deletedAt" IS NULL`, id)
	b, err := pgx.CollectExactlyOneRow(rows, scanBook)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, exception(http.StatusNotFound, "Book "+strconv.Itoa(id)+" not found")
	}
	if err != nil {
		return b, known(err)
	}
	return b, nil
}

func (a *app) books(r *request) error {
	q := readQuery(r.URL.RawQuery)
	if v, ok := q["page"]; ok {
		x := math.NaN()
		if s, ok := v.(string); ok {
			x = textNumber(s)
		}
		q["page"] = x
	}
	if _, err := validate(q, bookQuery); err != nil {
		return err
	}
	where, args := ` WHERE b."deletedAt" IS NULL`, []any{}
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if s, _ := q["search"].(string); s != "" {
		p := arg(s)
		where += ` AND (b.title ILIKE '%' || ` + p + ` || '%' OR a.name LIKE ` + p + ` || '%')`
	}
	if s, _ := q["topic"].(string); s != "" {
		where += ` AND b.topics @> ARRAY[` + arg(s) + `]::text[]`
	}
	if q["free"] == "true" || q["free"] == "1" {
		where += ` AND NOT EXISTS (SELECT 1 FROM "Loan" l WHERE l."bookId" = b.id AND l."returnedAt" IS NULL)`
	}
	order, page := `b.title`, 1.0
	if q["sort"] == "price" {
		order = `b.price`
	}
	if x, ok := q["page"].(float64); ok {
		page = x
	}
	skip := (page - 1) * pageSize
	if skip >= 1<<63 {
		return errUnknownValue
	}
	ctx := r.Context()
	var total int
	var found []book
	err := pgx.BeginFunc(ctx, a.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*)`+bookTables+where, args...).Scan(&total); err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, `SELECT `+bookColumns+bookTables+where+` ORDER BY `+order+`, b.id LIMIT 5 OFFSET `+arg(int64(skip)), args...)
		var err error
		found, err = pgx.CollectRows(rows, scanBook)
		return err
	})
	if err != nil {
		return known(err)
	}
	if found == nil {
		found = []book{}
	}
	r.data(http.StatusOK, map[string]any{"total": total, "pages": (total + pageSize - 1) / pageSize, "books": found})
	return nil
}

func (a *app) book(r *request) error {
	x, err := r.id()
	if err != nil {
		return err
	}
	id, err := whole(x)
	if err != nil {
		return err
	}
	b, err := oneBook(r.Context(), a.db, id)
	if err != nil {
		return err
	}
	r.data(http.StatusOK, b)
	return nil
}

func (a *app) addBook(r *request) error {
	in, err := validate(r.body, newBook)
	if err != nil {
		return err
	}
	names, places, args := []string{`"authorId"`, `"createdAt"`}, []string{"$1", "$2"}, []any{0, now()}
	add := func(name string, v any) {
		args = append(args, v)
		names, places = append(names, name), append(places, "$"+strconv.Itoa(len(args)))
	}
	add("isbn", in["isbn"])
	add("title", in["title"])
	add("price", numberText(in["price"].(float64)))
	if s, ok := in["published"].(string); ok {
		day, ok := day10(s)
		if !ok {
			return errUnknownValue
		}
		add("published", day)
	}
	for _, name := range []string{"copies", "topics"} {
		switch v := in[name].(type) {
		case nil:
			if _, given := in[name]; given {
				return errUnknownValue // null isn't the same as nothing
			}
		case float64:
			add(name, int(v))
		case []any:
			add(name, v)
		}
	}
	ctx := r.Context()
	var made book
	err = pgx.BeginFunc(ctx, a.db, func(tx pgx.Tx) error {
		var author int
		err := tx.QueryRow(ctx, `SELECT id FROM "Author" WHERE name = $1`, in["author"]).Scan(&author)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `INSERT INTO "Author" (name) VALUES ($1) RETURNING id`, in["author"]).Scan(&author)
		}
		if err != nil {
			return err
		}
		args[0] = author
		var id int
		if err := tx.QueryRow(ctx, `INSERT INTO "Book" (`+strings.Join(names, ", ")+`) VALUES (`+strings.Join(places, ", ")+`) RETURNING id`, args...).Scan(&id); err != nil {
			return err
		}
		made, err = oneBook(ctx, tx, id)
		return err
	})
	if err != nil {
		return known(err)
	}
	r.data(http.StatusCreated, made)
	return nil
}

func (a *app) changeBook(r *request) error {
	x, err := r.id()
	if err != nil {
		return err
	}
	in, err := validate(r.body, changedBook)
	if err != nil {
		return err
	}
	id, err := whole(x)
	if err != nil {
		return err
	}
	ctx := r.Context()
	if _, err := oneBook(ctx, a.db, id); err != nil {
		return err
	}
	var set []string
	args := []any{id}
	for _, name := range []string{"title", "copies", "price"} {
		v, ok := in[name]
		if !ok {
			continue
		}
		switch x := v.(type) {
		case nil:
			return errUnknownValue
		case float64:
			v = numberText(x)
		}
		args = append(args, v)
		set = append(set, name+" = $"+strconv.Itoa(len(args)))
	}
	if len(set) > 0 {
		if _, err := a.db.Exec(ctx, `UPDATE "Book" SET `+strings.Join(set, ", ")+` WHERE id = $1`, args...); err != nil {
			return known(err)
		}
	}
	changed, err := oneBook(ctx, a.db, id)
	if err != nil {
		return err
	}
	r.data(http.StatusOK, changed)
	return nil
}

func (a *app) removeBook(r *request) error {
	x, err := r.id()
	if err != nil {
		return err
	}
	id, err := whole(x)
	if err != nil {
		return err
	}
	b, err := oneBook(r.Context(), a.db, id)
	if err != nil {
		return err
	}
	if b.Available != b.Copies {
		return exception(http.StatusConflict, "Some copies are lent")
	}
	if _, err := a.db.Exec(r.Context(), `UPDATE "Book" SET "deletedAt" = $2 WHERE id = $1`, id, now()); err != nil {
		return known(err)
	}
	r.w.WriteHeader(http.StatusNoContent)
	return nil
}
