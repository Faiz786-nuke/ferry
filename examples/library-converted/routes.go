package main

import (
	"errors"
	"math"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
)

type member struct{ id, email, level string }

type route struct {
	method, path string
	guard        int
	run          func(*app, *request) error
}

const (
	anyone = iota
	members
	goldOnly
)

var routes = []route{
	{"GET", "/health", anyone, (*app).health},
	{"GET", "/api/books", anyone, (*app).books},
	{"GET", "/api/books/:id", anyone, (*app).book},
	{"POST", "/api/books", goldOnly, (*app).addBook},
	{"PATCH", "/api/books/:id", goldOnly, (*app).changeBook},
	{"DELETE", "/api/books/:id", goldOnly, (*app).removeBook},
	{"GET", "/api/loans", members, (*app).loans},
	{"POST", "/api/loans", members, (*app).lend},
	{"POST", "/api/loans/:id/return", members, (*app).giveBack},
}

// match compares without regard to case, and one slash at the end is fine.
func match(pattern, path string) (param string, ok bool) {
	want, got := strings.Split(pattern, "/"), strings.Split(strings.TrimSuffix(path, "/"), "/")
	if len(want) != len(got) {
		return "", false
	}
	for i, w := range want {
		if w == ":id" && got[i] != "" {
			param = got[i]
		} else if strings.ToLower(got[i]) != w {
			return "", false
		}
	}
	return param, true
}

func (a *app) routes() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, raw *http.Request) {
		if !ascii(raw.RequestURI) { // Node.js can't read such a request and hangs up
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r := &request{Request: raw, w: w}
		if err := a.serve(r); err != nil {
			r.fail(err)
		}
	})
}

// serve works in NestJS's order: the body, the guard, then the input.
func (a *app) serve(r *request) error {
	if err := r.readBody(); err != nil {
		return err
	}
	target := fromLatin1(r.RequestURI)
	path, _, _ := strings.Cut(target, "?")
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	for _, t := range routes {
		param, ok := match(t.path, path)
		if !ok || t.method != method {
			continue
		}
		var err error
		if r.param, err = unescapeParam(param); err != nil {
			return err
		}
		if err := a.guard(r, t.guard); err != nil {
			return err
		}
		return t.run(a, r)
	}
	lower := strings.ToLower(path)
	if _, health := match("/health", path); health || lower == "/api" || strings.HasPrefix(lower, "/api/") {
		for part := range strings.SplitSeq(path, "/") { // NestJS's own route for unknown paths decodes them
			if _, err := unescapeParam(part); err != nil {
				return err
			}
		}
		return exception(http.StatusNotFound, "Cannot "+r.Method+" "+target)
	}
	r.page()
	return nil
}

func (a *app) guard(r *request, level int) error {
	if level == anyone {
		return nil
	}
	stranger := exception(http.StatusUnauthorized, "Say who you are")
	email := strings.ToLower(fromLatin1(strings.Join(r.Header.Values("X-Member"), ", ")))
	if email == "" {
		return stranger
	}
	err := a.db.QueryRow(r.Context(), `SELECT id, email, level::text FROM "Member" WHERE email = $1`, email).Scan(&r.member.id, &r.member.email, &r.member.level)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return stranger
	case err != nil:
		return known(err)
	case level == goldOnly && r.member.level != "gold":
		return exception(http.StatusForbidden, "Forbidden resource")
	}
	return nil
}

// id is the number in the path. JavaScript converts it first, so 0x1 and 1e0
// are 1.
func (r *request) id() (float64, error) {
	x := textNumber(r.param)
	if math.IsNaN(x) || x != math.Trunc(x) || math.Abs(x) >= 1e21 {
		return 0, exception(http.StatusBadRequest, "Validation failed (numeric string is expected)")
	}
	return x, nil
}

func (a *app) health(r *request) error {
	r.data(http.StatusOK, map[string]string{"status": "ok"})
	return nil
}
