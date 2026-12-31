package main

import (
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
)

const (
	largestBody  = 8192
	longestParam = 100
)

type route struct {
	open                bool // needs no key
	params, query, body *schema
	run                 func(*app, *request) error
}

var byID = &schema{types: []string{"object"}, fields: []field{{"id", &schema{types: []string{"integer"}, min: limit(1.0)}}}}

var routes = map[string]route{
	"GET /health":                   {open: true, run: (*app).health},
	"GET /v1/me":                    {run: (*app).me},
	"GET /v1/tickets":               {query: listQuery, run: (*app).list},
	"POST /v1/tickets":              {body: newTicket, run: (*app).create},
	"GET /v1/tickets/stats":         {run: (*app).stats},
	"GET /v1/tickets/:id":           {params: byID, run: (*app).get},
	"PATCH /v1/tickets/:id":         {params: byID, body: changes, run: (*app).change},
	"DELETE /v1/tickets/:id":        {params: byID, run: (*app).remove},
	"POST /v1/tickets/:id/comments": {params: byID, body: newComment, run: (*app).comment},
}

// find picks the route. Upper and lower case differ.
func find(method, path string) (route, string, bool) {
	if method == http.MethodHead {
		method = http.MethodGet
	}
	if r, ok := routes[method+" "+path]; ok {
		return r, "", true
	}
	rest, ok := strings.CutPrefix(path, "/v1/tickets/")
	if !ok {
		return route{}, "", false
	}
	id, more, deeper := strings.Cut(rest, "/")
	name := "/v1/tickets/:id"
	if deeper {
		name += "/" + more
	}
	r, ok := routes[method+" "+name]
	param, _ := url.PathUnescape(id)
	return r, param, ok
}

// tooLong says whether the parameter of a ticket's address is too long, which
// Fastify checks before it knows whether the rest of the address fits.
func tooLong(method, path string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPatch, http.MethodDelete:
	default:
		return false
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(path, "/v1/tickets/"), "/") // "" for other addresses
	param, _ := url.PathUnescape(id)
	return units(param) > longestParam
}

func (a *app) routes() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := fromLatin1(r.RequestURI)
		if !ascii(r.RequestURI) {
			hangUp(w)
			return
		}
		path, query := target, ""
		if i := strings.IndexAny(target, "?#"); i >= 0 {
			path, query = target[:i], target[i+1:]
		}
		if badAddress(path) {
			sendJSON(w, http.StatusBadRequest, "application/json", map[string]any{"error": "Bad Request", "code": "FST_ERR_BAD_URL", "message": "'" + target + "' is not a valid url component", "statusCode": 400})
			return
		}
		if path = plain(path); len(path) > 1 { // one slash at the end doesn't matter
			path = strings.TrimSuffix(path, "/")
		}
		if tooLong(r.Method, path) {
			sendJSON(w, http.StatusRequestURITooLong, "application/json", map[string]any{"error": "Bad Request", "code": "FST_ERR_MAX_PARAM_LENGTH", "message": "'" + path + "' is exceeding the max param length", "statusCode": 414})
			return
		}
		route, param, ok := find(r.Method, path)
		var err error
		if ok {
			call := &request{Request: r, w: w, id: param}
			if route.query != nil {
				call.query = readQuery(query)
			}
			err = a.serve(route, call)
		} else if _, err = readBody(r, largestBody, true); err == nil {
			err = errNotFound
		}
		answerError(w, r, target, err)
	})
}

func answerError(w http.ResponseWriter, r *http.Request, target string, err error) {
	var p problem
	var f failure
	var bad *invalid
	switch {
	case err == nil:
	case errors.Is(err, errNotFound):
		path, _, _ := strings.Cut(target, "?")
		sendJSON(w, http.StatusNotFound, contentType, map[string]string{"title": "nothing at " + r.Method + " " + path})
	case errors.As(err, &bad):
		sendJSON(w, http.StatusUnprocessableEntity, contentType, map[string]any{"title": "invalid", "in": bad.in, "fields": []string{bad.Error()}})
	case errors.As(err, &p):
		body := map[string]any{"title": p.title}
		maps.Copy(body, p.extra)
		sendJSON(w, p.status, "application/problem+json; charset=utf-8", body)
	case errors.As(err, &f):
		sendJSON(w, f.status, contentType, map[string]string{"title": f.message})
	default:
		slog.Error("request failed", "err", err)
		sendJSON(w, http.StatusInternalServerError, contentType, map[string]string{"title": "internal"})
	}
}

// serve works in Fastify's order: the key, the body, then the schemas.
func (a *app) serve(route route, r *request) (err error) {
	if !route.open {
		if r.person, err = a.authenticate(r); err != nil {
			return err
		}
	}
	if r.body, err = readBody(r.Request, largestBody, false); err != nil {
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
			bad.in = part.name
			return bad
		}
	}
	return route.run(a, r)
}

func (a *app) health(r *request) error {
	sendJSON(r.w, http.StatusOK, contentType, map[string]any{"ok": true, "uptime": "yes"})
	return nil
}
