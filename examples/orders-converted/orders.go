package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"
)

const cols = "id, customer, item, quantity, price::text, status, created_at, updated_at"

type stamp time.Time

func (t stamp) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Time(t).UTC().Format("2006-01-02T15:04:05.000Z") + `"`), nil
}

type order struct {
	ID        int64  `json:"id"`
	Customer  string `json:"customer"`
	Item      string `json:"item"`
	Quantity  int32  `json:"quantity"`
	Price     string `json:"price"`
	Status    string `json:"status"`
	CreatedAt stamp  `json:"created_at"`
	UpdatedAt stamp  `json:"updated_at"`
}

func scan(r pgx.Row) (o order, err error) {
	var created, updated time.Time
	err = r.Scan(&o.ID, &o.Customer, &o.Item, &o.Quantity, &o.Price, &o.Status, &created, &updated)
	o.CreatedAt, o.UpdatedAt = stamp(created), stamp(updated)
	return o, err
}

func internal(w http.ResponseWriter, err error) {
	slog.Error("request failed", "err", err)
	sendJSON(w, http.StatusInternalServerError, contentType, problem{"internal"})
}

const maxBody = 65536

var errBody = errors.New("invalid JSON")

func units(s string) int { return len(utf16.Encode([]rune(s))) }

// read parses the body like JSON.parse. The limit counts UTF-16 units.
func read(r *http.Request) (map[string]any, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, 3*maxBody+1))
	if err != nil || len(b) > 3*maxBody || units(string(b)) > maxBody {
		return nil, errBody
	}
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, errBody
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errBody
	}
	m, _ := v.(map[string]any) // other values have no fields
	return m, nil
}

func text(v any) (string, bool) {
	s, ok := v.(string)
	n := units(s)
	return s, ok && n > 0 && n <= 200
}

var priceRe = regexp.MustCompile(`^\d{1,10}\.\d{2}$`)

// price accepts numbers too, because RegExp.test turns its argument into text.
// A list with one price also passes, and then fails in the database.
func price(v any) (string, bool) {
	if l, isList := v.([]any); isList && len(l) == 1 {
		s, ok := price(l[0])
		return "{" + s + "}", ok
	}
	s, ok := v.(string)
	if n, isNumber := v.(json.Number); isNumber {
		f, err := n.Float64()
		s, ok = strconv.FormatFloat(f, 'f', -1, 64), err == nil
	}
	return s, ok && priceRe.MatchString(s)
}

func (a *app) createOrder(w http.ResponseWriter, r *http.Request) {
	b, err := read(r)
	if err != nil {
		sendJSON(w, http.StatusBadRequest, contentType, problem{"invalid JSON"})
		return
	}
	customer, ok1 := text(b["customer"])
	item, ok2 := text(b["item"])
	number, _ := b["quantity"].(json.Number)
	quantity, err := number.Float64()
	amount, ok3 := price(b["price"])
	if !ok1 || !ok2 || err != nil || quantity != math.Trunc(quantity) || quantity < 1 || !ok3 {
		sendJSON(w, http.StatusBadRequest, contentType, problem{"invalid order"})
		return
	}
	if quantity > math.MaxInt32 {
		internal(w, errors.New("quantity is out of range for the column"))
		return
	}
	var key *string
	if v := latin1(strings.Join(r.Header.Values("Idempotency-Key"), ", ")); v != "" {
		key = &v
	}
	o, err := scan(a.db.QueryRow(r.Context(), `INSERT INTO orders (customer, item, quantity, price, idempotency_key) VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (idempotency_key) DO UPDATE SET idempotency_key = excluded.idempotency_key RETURNING `+cols,
		customer, item, int32(quantity), amount, key))
	if err != nil {
		internal(w, err)
		return
	}
	sendJSON(w, http.StatusCreated, contentType, o)
}

// first is URLSearchParams.get: "+" is a space, ";" separates nothing, and a
// broken escape stays as it is.
func first(query, name string) string {
	decode := func(s string) string {
		s = strings.ReplaceAll(s, "+", " ")
		var b strings.Builder
		for i := 0; i < len(s); i++ {
			if s[i] == '%' && i+2 < len(s) {
				if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
					b.WriteByte(byte(n))
					i += 2
					continue
				}
			}
			b.WriteByte(s[i])
		}
		return strings.ToValidUTF8(b.String(), "\uFFFD")
	}
	for part := range strings.SplitSeq(query, "&") {
		k, v, _ := strings.Cut(part, "=")
		if decode(k) == name {
			return decode(v)
		}
	}
	return ""
}

func (a *app) listOrders(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.Query(r.Context(), `SELECT `+cols+` FROM orders WHERE customer = $1 ORDER BY id DESC LIMIT 20`, first(r.URL.RawQuery, "customer"))
	if err != nil {
		internal(w, err)
		return
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (order, error) { return scan(r) })
	if err != nil {
		internal(w, err)
		return
	}
	sendJSON(w, http.StatusOK, contentType, struct {
		Orders []order `json:"orders"`
	}{list})
}

func (a *app) one(w http.ResponseWriter, o order, err error) {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		sendJSON(w, http.StatusNotFound, contentType, problem{"not found"})
	case err != nil:
		internal(w, err)
	default:
		sendJSON(w, http.StatusOK, contentType, o)
	}
}

func (a *app) getOrder(w http.ResponseWriter, r *http.Request, id string) {
	o, err := scan(a.db.QueryRow(r.Context(), `SELECT `+cols+` FROM orders WHERE id = $1`, id))
	a.one(w, o, err)
}

func (a *app) updateOrder(w http.ResponseWriter, r *http.Request, id string) {
	b, err := read(r)
	if err != nil {
		sendJSON(w, http.StatusBadRequest, contentType, problem{"invalid JSON"})
		return
	}
	status, _ := b["status"].(string)
	if status != "new" && status != "paid" && status != "shipped" {
		sendJSON(w, http.StatusBadRequest, contentType, problem{"invalid status"})
		return
	}
	o, err := scan(a.db.QueryRow(r.Context(), `UPDATE orders SET status = $2, updated_at = now() WHERE id = $1 RETURNING `+cols, id, status))
	a.one(w, o, err)
}

// latin1 reads a header like Node, which takes each byte as one character.
func latin1(s string) string {
	r := make([]rune, len(s))
	for i := range len(s) {
		r[i] = rune(s[i])
	}
	return string(r)
}
