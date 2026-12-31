package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

func (s *service) account(r *request) error {
	var a struct {
		ID      string  `json:"id"`
		Name    string  `json:"name"`
		Nick    *string `json:"nick"`
		Balance string  `json:"balance"` // too large for a number in JavaScript
		Rate    string  `json:"rate"`
		Data    any     `json:"data"`
		Since   string  `json:"since"`
	}
	var data []byte
	var since time.Time
	err := s.db.QueryRow(r.Context(), "SELECT id::text, name, nick, balance::text, rate::text, data::text, since FROM accounts WHERE id = $1", r.param).
		Scan(&a.ID, &a.Name, &a.Nick, &a.Balance, &a.Rate, &data, &since)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.send(http.StatusNotFound, textType, "Not Found")
	}
	if err != nil {
		return err
	}
	// The numbers in it lose digits, as in the old service.
	if err := json.Unmarshal(data, &a.Data); err != nil {
		return err
	}
	a.Since = since.UTC().Format("2006-01-02T15:04:05.000Z")
	return r.json(http.StatusOK, a)
}

func (s *service) updateAccount(r *request) error {
	nick, name := field(r.body, "nick"), field(r.body, "name")
	set := nick != missing{}
	if _, ok := nick.(string); set && nick != nil && !ok {
		return r.json(http.StatusBadRequest, map[string]string{"error": "nick"})
	}
	if !set {
		nick = nil
	}
	newName, err := databaseText(name)
	if err != nil {
		return err
	}
	var a struct {
		ID   string  `json:"id"`
		Name string  `json:"name"`
		Nick *string `json:"nick"`
	}
	err = s.db.QueryRow(r.Context(), "UPDATE accounts SET nick = CASE WHEN $2 THEN $3 ELSE nick END, name = coalesce($4, name) WHERE id = $1 RETURNING id::text, name, nick",
		r.param, set, nick, newName).Scan(&a.ID, &a.Name, &a.Nick)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.json(http.StatusNotFound, nil)
	}
	if err != nil {
		return err
	}
	return r.json(http.StatusOK, a)
}

// databaseText is how the pg package sends a value of any type for a text
// column. Everything that counts as false becomes null.
func databaseText(v any) (*string, error) {
	if !truthy(v) {
		return nil, nil
	}
	var out string
	switch x := v.(type) {
	case []any:
		out = arrayText(x)
	case map[string]any:
		b, err := jsonText(x)
		if err != nil {
			return nil, err
		}
		out = b
	default:
		t, err := text(v)
		if err != nil {
			return nil, err
		}
		out = t
	}
	return &out, nil
}

func jsonText(v any) (string, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return strings.TrimSuffix(b.String(), "\n"), err
}

func arrayText(l []any) string {
	parts := make([]string, len(l))
	for i, e := range l {
		switch x := e.(type) {
		case nil:
			parts[i] = "NULL"
		case []any:
			parts[i] = arrayText(x)
		default:
			t, err := databaseText(e)
			if err != nil || t == nil { // false, 0 and "" are values here
				s, _ := text(e)
				t = &s
			}
			parts[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(*t) + `"`
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func (s *service) shorten(r *request) error {
	v, ok := field(r.body, "text").(string)
	if !ok {
		return r.send(http.StatusUnprocessableEntity, htmlType, "text is missing")
	}
	given := field(r.body, "max")
	if given == (missing{}) {
		given = 10.0
	}
	limit, err := number(given)
	if err != nil {
		return err
	}
	t := r.halves("text", v)
	out := struct {
		Text   halves `json:"text"`
		Length int    `json:"length"`
		Words  int    `json:"words"`
	}{Text: t, Length: len(t), Words: len(strings.FieldsFunc(string(utf16.Decode(t)), isSpace))}
	if float64(len(t)) > limit {
		end := math.Trunc(limit - 1)
		if end < 0 { // counts from the end
			end = math.Max(0, float64(len(t))+end)
		}
		out.Text = append(slices.Clone(t[:int(end)]), '…')
	}
	return r.json(http.StatusOK, out)
}

func (s *service) password(r *request) error {
	v, err := text(field(r.body, "password"))
	if err != nil {
		return err
	}
	p := utf16.Encode([]rune(v))
	if _, ok := field(r.body, "password").(string); ok {
		p = r.halves("password", v)
	}
	has := func(from, to uint16) bool {
		return slices.ContainsFunc(p, func(c uint16) bool { return c >= from && c <= to })
	}
	good := len(p) >= 8 && len(p) <= 64 && has('a', 'z') && has('A', 'Z') && has('0', '9')
	for i, c := range p {
		lineEnd := c == '\n' || c == '\r' || c == 0x2028 || c == 0x2029
		if lineEnd || i > 1 && c == p[i-1] && c == p[i-2] {
			good = false
		}
	}
	code := http.StatusBadRequest
	if good {
		code = http.StatusOK
	}
	return r.json(code, map[string]bool{"ok": good})
}

func (s *service) search(r *request) error {
	a := []any{}
	switch x := field(r.query, "a").(type) {
	case missing:
	case []any:
		a = x
	default:
		a = append(a, x)
	}
	least, err := number(field(field(r.query, "f"), "min"))
	if err != nil {
		return err
	}
	if math.IsNaN(least) {
		least = 0
	}
	given := make([]string, 0, len(r.query))
	for k := range r.query {
		given = append(given, k)
	}
	slices.SortFunc(given, compareText)
	return r.json(http.StatusOK, map[string]any{"a": a, "min": jsonNumber(least), "given": given})
}

// compareText orders texts like JavaScript, by UTF-16 units.
func compareText(a, b string) int {
	return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
}

func (s *service) price(r *request) error {
	price, discount := field(r.body, "price"), field(r.body, "discount")
	total, isNumber := price.(float64)
	if truthy(discount) || truthy(field(r.body, "codes")) { // calculating makes a number of anything
		n, err := number(price)
		if err != nil {
			return err
		}
		total, isNumber = n, true
	}
	if truthy(discount) {
		d, err := number(discount)
		if err != nil {
			return err
		}
		total -= float64(total * (d / 100))
	}
	if truthy(field(r.body, "codes")) {
		total--
	}
	if !isNumber {
		return errType // the old service calls toFixed on it
	}
	return r.json(http.StatusOK, map[string]any{"total": jsonNumber(twoDecimals(total)), "free": !truthy(total), "raw": jsonNumber(total)})
}

var inHTML = strings.NewReplacer("&", "&#38;", "<", "&#60;", ">", "&#62;", `"`, "&#34;", "'", "&#39;")

func (s *service) hello(r *request) error {
	given := field(r.query, "name")
	name := "you"
	if truthy(given) {
		var err error
		if name, err = text(given); err != nil {
			return err
		}
	}
	if r.accepts("text/html", "application/json") == "application/json" {
		if given == any(missing{}) {
			given = nil
		}
		return r.json(http.StatusOK, map[string]any{"hello": given})
	}
	return r.send(http.StatusOK, htmlType, "<p>Hello, "+inHTML.Replace(name)+"!</p>")
}

type votes []struct {
	option string
	n      int
}

// MarshalJSON has the order of an object in JavaScript: whole numbers first,
// by size, and then the rest as given.
func (v votes) MarshalJSON() ([]byte, error) {
	index := func(s string) int64 {
		if n, err := strconv.ParseUint(s, 10, 32); err == nil && n < math.MaxUint32 && strconv.FormatUint(n, 10) == s {
			return int64(n)
		}
		return math.MaxInt64
	}
	v = slices.Clone(v)
	slices.SortStableFunc(v, func(a, b struct {
		option string
		n      int
	}) int {
		x, y := index(a.option), index(b.option)
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
		return 0
	})
	b := []byte("{")
	for i, x := range v {
		if i > 0 {
			b = append(b, ',')
		}
		k, err := json.Marshal(x.option)
		if err != nil {
			return nil, err
		}
		b = fmt.Appendf(append(b, k...), ":%d", x.n)
	}
	return append(b, '}'), nil
}

func (s *service) votes(r *request) error {
	rows, err := s.db.Query(r.Context(), "SELECT option, n FROM votes")
	if err != nil {
		return err
	}
	defer rows.Close()
	all := votes{}
	for rows.Next() {
		var v struct {
			option string
			n      int
		}
		if err := rows.Scan(&v.option, &v.n); err != nil {
			return err
		}
		all = append(all, v)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	slices.SortFunc(all, func(a, b struct {
		option string
		n      int
	}) int {
		if a.n != b.n {
			return b.n - a.n
		}
		return compareText(a.option, b.option)
	})
	return r.json(http.StatusOK, all)
}

func (s *service) vote(r *request) error {
	o := cases.Lower(language.Und).String(r.param)
	count := s.count(o)
	if _, err := s.db.Exec(r.Context(), "INSERT INTO votes VALUES ($1, 1) ON CONFLICT (option) DO UPDATE SET n = votes.n + 1", o); err != nil {
		return err
	}
	return r.json(http.StatusCreated, map[string]any{"option": o, "sinceStart": count})
}

// count adds one vote. The old service counts in a plain object, which already
// has a "constructor" and a "__proto__". Adding 1 to the first gives a text.
func (s *service) count(o string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch n := s.counts[o].(type) {
	case int:
		s.counts[o] = n + 1
	case string:
		s.counts[o] = n + "1"
	default:
		switch o {
		case "__proto__":
			return struct{}{} // it can't be replaced by a text, and is sent as {}
		case "constructor":
			s.counts[o] = "function Object() { [native code] }1"
		default:
			s.counts[o] = 1
		}
	}
	return s.counts[o]
}

func (s *service) redirect(r *request) error {
	to := field(r.query, "to")
	code := http.StatusFound
	if !truthy(to) {
		to, code = "home", http.StatusMovedPermanently
	}
	seen, ok := to.(string)
	if !ok {
		s, err := jsonText(to)
		if err != nil {
			return err
		}
		seen = "j:" + s
	}
	r.w.Header().Set("Set-Cookie", fmt.Sprintf("seen=%s; Max-Age=60; Path=/; Expires=%s; HttpOnly; SameSite=Lax",
		encodeComponent(seen), time.Now().Add(time.Minute).UTC().Format(http.TimeFormat)))
	name, err := text(to)
	if err != nil {
		return err // with the cookie, as in the old service
	}
	place := "/hello?name=" + encodeComponent(name)
	r.w.Header().Set("Location", place)
	r.w.Header().Set("Vary", "Accept")
	message := http.StatusText(code) + ". Redirecting to "
	switch r.accepts("text/plain", "text/html") {
	case "text/plain":
		return r.send(code, textType, message+place)
	case "text/html":
		return r.send(code, htmlType, "<p>"+message+escape(place)+"</p>")
	}
	r.w.WriteHeader(code)
	return nil
}
