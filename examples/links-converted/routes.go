package main

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	largestBody  = 4096
	longestParam = 100
)

type route struct {
	params, query, body *schema
	run                 func(*app, *request) error
}

var byID = &schema{types: []string{"object"}, fields: []field{{"id", &schema{types: []string{"integer"}, min: limit(1.0), max: limit(2147483647.0)}}}}

// find picks the route. Upper and lower case differ, and so does a slash at the
// end, except for the list itself.
func find(method, path string) (route, string, bool) {
	if method == http.MethodHead {
		method = http.MethodGet
	}
	if path == "/health" && method == http.MethodGet {
		return route{run: (*app).health}, "", true
	}
	if path == "/links" || path == "/links/" {
		switch method {
		case http.MethodGet:
			return route{query: listQuery, run: (*app).list}, "", true
		case http.MethodPost:
			return route{body: newLink, run: (*app).create}, "", true
		}
		if path == "/links" {
			return route{}, "", false
		}
	}
	dir, param, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	param, err := url.PathUnescape(param)
	if err != nil || strings.Contains(path[min(len(dir)+2, len(path)):], "/") || strings.Count(path, "/") != 2 || units(param) > longestParam {
		return route{}, "", false
	}
	switch {
	case dir == "links" && method == http.MethodGet:
		return route{params: byID, run: (*app).get}, param, true
	case dir == "links" && method == http.MethodDelete:
		return route{params: byID, run: (*app).remove}, param, true
	case dir == "go" && method == http.MethodGet:
		return route{run: (*app).follow}, param, true
	}
	return route{}, "", false
}

func (a *app) routes() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := fromLatin1(r.RequestURI)
		if !ascii(r.RequestURI) {
			hangUp(w)
			return
		}
		path, query := target, ""
		if i := strings.IndexAny(target, "?;#"); i >= 0 {
			path, query = target[:i], target[i+1:]
		}
		if badAddress(path) {
			sendJSON(w, http.StatusBadRequest, "application/json", map[string]any{"error": "Bad Request", "code": "FST_ERR_BAD_URL", "message": "'" + target + "' is not a valid url component", "statusCode": 400})
			return
		}
		route, param, ok := find(r.Method, plain(path))
		var err error
		var f failure
		if ok {
			call := &request{Request: r, w: w, id: param}
			if route.query != nil {
				call.query = readQuery(query)
			}
			err = a.serve(route, call)
		} else if _, err = readBody(r, largestBody); err == nil || errors.As(err, &f) && f.status == http.StatusUnsupportedMediaType {
			err = errNotFound // a body that can't be read is reported first
		}
		switch {
		case err == nil:
		case errors.Is(err, errNotFound):
			sendJSON(w, http.StatusNotFound, contentType, map[string]any{"message": "Route " + r.Method + ":" + target + " not found", "error": "Not Found", "statusCode": 404})
		case errors.As(err, &f):
			if f.status >= http.StatusInternalServerError {
				slog.Error("request failed", "err", err, "code", f.code)
			}
			f.send(w)
		default:
			slog.Error("request failed", "err", err)
			f = failure{status: http.StatusInternalServerError, message: "The database can't be reached"}
			if pg := (*pgconn.PgError)(nil); errors.As(err, &pg) {
				f.code, f.message = pg.Code, pg.Message
			}
			f.send(w)
		}
	})
}

// serve reads and checks the input in Fastify's order, then runs the handler.
func (a *app) serve(route route, r *request) (err error) {
	if r.body, err = readBody(r.Request, largestBody); err != nil {
		return err
	}
	r.params = &object{m: map[string]any{}}
	r.params.set("id", r.id)
	for _, part := range []struct {
		name string
		rule *schema
		v    *any
	}{{"params", route.params, limit[any](r.params)}, {"body", route.body, &r.body}, {"querystring", route.query, limit[any](r.query)}} {
		if part.rule == nil {
			continue
		}
		if bad := part.rule.check(part.v, ""); bad != nil {
			return failure{http.StatusBadRequest, "FST_ERR_VALIDATION", part.name + bad.path + " " + bad.message}
		}
	}
	return route.run(a, r)
}

// plain decodes a path, but not characters that would change its parts.
func plain(path string) string {
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		if path[i] == '%' && i+2 < len(path) {
			if c, err := url.PathUnescape(path[i : i+3]); err == nil && !strings.Contains("%#$&+,/:;=?@", c) {
				b.WriteString(c)
				i += 2
				continue
			}
		}
		b.WriteByte(path[i])
	}
	return b.String()
}
