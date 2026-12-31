package trace

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ferry/internal/replay"
	"ferry/internal/testpg"

	"github.com/jackc/pgx/v5/pgxpool"
)

var ctx = context.Background()

var calls atomic.Int64

type bugs struct{ note, zone, extraRow, status, late, otherID, otherPlace bool }

// service is a small notes API with random IDs.
func service(t *testing.T, b bugs) (string, *pgxpool.Pool) {
	t.Helper()
	d := testpg.Old.Create(t)
	d.Exec(t, `CREATE TABLE notes (id text PRIMARY KEY, body text NOT NULL, at timestamptz(3) NOT NULL DEFAULT now(), n numeric(10,2) DEFAULT 1.10);
		CREATE TABLE audit (note text)`)
	db, err := pgxpool.New(ctx, d.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := Prepare(ctx, db); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /notes", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		raw := make([]byte, 8)
		_, _ = rand.Read(raw)
		id, at := hex.EncodeToString(raw), time.Now().UTC()
		if b.note {
			body = append(body, '!')
		}
		if _, err := db.Exec(r.Context(), `INSERT INTO notes (id, body, at) VALUES ($1, $2, $3)`, id, string(body), at); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if b.extraRow {
			_, _ = db.Exec(r.Context(), `INSERT INTO audit VALUES ('x')`)
		}
		if b.zone {
			at = at.Add(5*time.Hour + 30*time.Minute)
		}
		if b.otherID {
			id = strings.Repeat("0", 15) + "1"
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/notes/"+id)
		if b.otherPlace {
			w.Header().Set("Location", "/notes/"+strings.Repeat("0", 16))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "at": at.Format("2006-01-02T15:04:05.000Z")})
	})
	mux.HandleFunc("GET /notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body string
		if err := db.QueryRow(r.Context(), `SELECT body FROM notes WHERE id=$1`, r.PathValue("id")).Scan(&body); err != nil {
			w.WriteHeader(404)
			return
		}
		if b.status {
			w.WriteHeader(202)
		}
		if b.late { // writes after the answer
			go func() { _, _ = db.Exec(ctx, `INSERT INTO audit VALUES (pg_sleep(0.05)::text)`) }()
			time.Sleep(10 * time.Millisecond)
		}
		fmt.Fprintf(w, "%s %s", body, strings.Repeat("x", int(calls.Add(1)))) // another length each time: can't be compared
	})
	mux.HandleFunc("DELETE /notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = db.Exec(r.Context(), `DELETE FROM notes WHERE id=$1`, r.PathValue("id"))
		w.WriteHeader(204)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s.URL, db
}

var reqs = []replay.Request{
	{Method: "POST", Path: "/notes", Body: []byte("hello")},
	{Method: "GET", Path: "/notes/{{1.body.id}}"},
	{Method: "DELETE", Path: "/notes/{{1.body.id}}"},
	{Method: "GET", Path: "/notes/{{1.body.id}}"},
	{Method: "GET", Path: "/notes/{{9.body.id}}"},
}

func run(t *testing.T, b bugs) Trace {
	t.Helper()
	url, db := service(t, b)
	tr, err := Run(ctx, url, db, reqs)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestLearnAndCompare(t *testing.T) {
	first, second := run(t, bugs{}), run(t, bugs{})
	if s := first.Steps; s[0].Status != 200 || s[1].Status != 200 || s[2].Status != 204 || s[3].Status != 404 || s[4].Status != 404 {
		t.Fatalf("references to earlier answers don't work: %+v", s)
	}
	rows := first.Steps[0].Rows["public.notes"]
	if len(rows) != 1 || rows[0].Op != "INSERT" || !strings.Contains(string(rows[0].New), `"n": 1.10`) || first.Steps[2].Rows["public.notes"][0].Op != "DELETE" || first.Steps[1].Rows != nil {
		t.Fatalf("changed rows: %+v", first.Steps)
	}
	v, err := Learn([]Trace{first, second})
	if err != nil {
		t.Fatal(err)
	}
	var form []string
	for _, p := range v[0].Form {
		form = append(form, strings.Join(p, "."))
	}
	slices.Sort(form)
	if got, want := strings.Join(form, " "), "body.at body.id header.Location rows.public.notes.0.new.at rows.public.notes.0.new.id"; got != want {
		t.Fatalf("found %s\nwant  %s", got, want)
	}
	if len(v[1].Unstable) != 1 || strings.Join(v[1].Unstable[0], ".") != "body.text" {
		t.Fatalf("a random length should be reported as not comparable: %+v", v[1])
	}

	// A stored trace must give the same verdict as a fresh one.
	raw, _ := json.Marshal(first)
	var stored Trace
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		b    bugs
		want string
	}{
		"same behaviour":          {bugs{}, ""},
		"wrong text stored":       {bugs{note: true}, "rows.public.notes.0.new.body differs"},
		"wrong time zone":         {bugs{zone: true}, "body.at is a time that is off"},
		"an extra row":            {bugs{extraRow: true}, "rows.public.audit is new"},
		"wrong status":            {bugs{status: true}, "status differs"},
		"a write after answering": {bugs{late: true}, "rows.public.audit is new"},
		"an ID that isn't stored": {bugs{otherID: true}, "rows.public.notes.0.new.id should repeat body.id"},
		"a link to nowhere":       {bugs{otherPlace: true}, "header.Location should repeat body.id"},
	} {
		ds, err := Compare(stored, run(t, c.b), v)
		if err != nil {
			t.Fatal(err)
		}
		var all []string
		for i, l := range ds {
			for _, d := range l {
				if d.String() == "" || strings.Contains(d.String(), "hello") {
					t.Errorf("%s: leaks a value: %s", name, d)
				}
				all = append(all, fmt.Sprintf("%d: %s", i+1, d))
			}
		}
		got := strings.Join(all, "; ")
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestDatabaseTimesHaveOneFormat(t *testing.T) {
	for in, want := range map[string]string{
		"2026-12-30T09:39:27.13+00:00":     "2026-12-30T09:39:27.130000+00:00",
		"2026-12-30T09:39:27+00:00":        "2026-12-30T09:39:27.000000+00:00",
		"2026-12-30T09:39:27.123456+00:00": "2026-12-30T09:39:27.123456+00:00",
		"2026-12-30T09:39:27.5":            "2026-12-30T09:39:27.500000",
		"2026-12-30T09:39:27.13Z":          "2026-12-30T09:39:27.13Z", // text written by the service
		"2026-12-30":                       "2026-12-30",
	} {
		if got := fullTimes(map[string]any{"at": in}).(map[string]any)["at"]; got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestNoAnswerIsADifference(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	up, err := Run(ctx, s.URL, nil, reqs[:1])
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	down, err := Run(ctx, s.URL, nil, reqs[:1])
	if err != nil {
		t.Fatal(err)
	}
	if ds, err := Compare(up, down, make([]Volatile, 1)); err != nil || len(ds[0]) == 0 {
		t.Fatal("a service that doesn't answer passed", err)
	}
	if _, err := Learn([]Trace{up}); err == nil {
		t.Fatal("one run says nothing about what changes")
	}
}

func TestTokens(t *testing.T) {
	step := func(role string, iat, life int) Step {
		c := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"role":%q,"iat":%d,"exp":%d}`, role, iat, iat+life))
		return Step{Status: 200, Body: []byte(`{"token":"eyJhbGciOiJIUzI1NiJ9.` + c + `.c2ln"}`)} // gitleaks:allow (made up)
	}
	old := []Trace{{Steps: []Step{step("user", 1700000000, 3600), step("user", 1700000000, 3600)}}, {Steps: []Step{step("user", 1700000009, 3600), step("user", 1700000009, 3600)}}}
	v, err := Learn(old)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		s    Step
		want string
	}{{"later second", step("user", 1700000021, 3600), ""}, {"other role", step("admin", 1700000020, 3600), "claims.role"}, {"other lifetime", step("user", 1700000020, 60), "seconds valid"}} {
		d, err := Compare(old[0], Trace{Steps: []Step{step("user", 1700000020, 3600), c.s}}, v)
		if err != nil || c.want == "" && len(d[1]) > 0 || c.want != "" && (!strings.Contains(fmt.Sprint(d[1]), c.want)) {
			t.Errorf("%s: %v %v", c.name, err, d)
		}
	}
	// References still get the text.
	if q := Filled(replay.Request{Path: "/{{1.body.token}}"}, old[0].Steps); !strings.HasPrefix(q.Path, "/eyJ") {
		t.Error(q.Path)
	}
}

func TestFineDifferences(t *testing.T) {
	step := func(cookie, body string) Step {
		return Step{Status: 200, Header: map[string]string{"Set-Cookie": cookie}, Body: []byte(body)}
	}
	const cookie, body = "s=1; Path=/; Expires=Wed, 30 Dec 2026 10:41:59 GMT; HttpOnly", `{"t":"x\ud83d"}`
	old := []Trace{{Steps: []Step{step(strings.Replace(cookie, ":59", ":52", 1), body)}}, {Steps: []Step{step(cookie, body)}, Started: time.Time{}.Add(7 * time.Second)}}
	v, err := Learn(old)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ cookie, body, want string }{
		{cookie, body, "[[]]"},
		{strings.TrimSuffix(cookie, "; HttpOnly"), body, "httponly"},
		{strings.Replace(cookie, "s=1", "s=2", 1), body, "value"},
		{cookie, "{\"t\":\"x\uFFFD\"}", "body.t"},
	} {
		d, err := Compare(old[0], Trace{Steps: []Step{step(c.cookie, c.body)}, Started: time.Time{}.Add(7 * time.Second)}, v)
		if got := fmt.Sprint(d); err != nil || !strings.Contains(got, c.want) {
			t.Errorf("%v %s, want %s", err, got, c.want)
		}
	}
	if got := string(halves([]byte(`"\ud83d\ude00 \\ud83d \ude00"`))); got != `"\ud83d\ude00 \\ud83d (half de00)"` {
		t.Error(got)
	}
}

// Node.js writes headers as Latin-1. Saved as JSON, such bytes would all become
// the same character, and different answers would look equal.
func TestHeaderText(t *testing.T) {
	for in, want := range map[string]string{"/plain": "/plain", "/caf\xe9": "/café", "/caf\xe8": "/cafè", "/é": "/é"} {
		if got := text(in); got != want {
			t.Errorf("text(%q) = %q, want %q", in, got, want)
		}
	}
}

// Go's client reports no answer for a redirect to an address that it can't read.
// Two services with different answers would then look the same.
func TestOddRedirectIsAnAnswer(t *testing.T) {
	var got []Step
	for _, to := range []string{"a\tb", "a\tc"} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", to)
			w.WriteHeader(http.StatusFound)
		}))
		tr, err := Run(ctx, s.URL, nil, reqs[:1])
		s.Close()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, tr.Steps[0])
	}
	if got[0].Status != 302 || got[0].Header["Location"] != "a\tb" || len(Same(got[0], got[1], Volatile{})) == 0 {
		t.Errorf("got %+v", got)
	}
}
