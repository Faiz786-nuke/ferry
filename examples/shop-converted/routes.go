package main

import (
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

// request is one call, after the middleware that every route shares.
type request struct {
	*http.Request
	w      http.ResponseWriter
	id     string // the parameter in the path, decoded
	parsed any    // the JSON body, or absent
	user   user
}

type absent struct{} // there was no JSON body

type handler func(a *app, r *request) error

type route struct {
	method string
	path   []string // lower case; ":" is a parameter
	steps  []handler
}

func at(method, path string, steps ...handler) route {
	return route{method, strings.Split(path, "/"), steps}
}

var table = []route{
	at("GET", "/healthz", (*app).healthz),
	at("POST", "/auth/register", (*app).register),
	at("POST", "/auth/login", (*app).login),
	at("GET", "/me", (*app).signedIn, (*app).me),
	at("GET", "/products", (*app).listProducts),
	at("GET", "/products/:", (*app).getProduct),
	at("POST", "/products", (*app).signedIn, (*app).admin, (*app).createProduct),
	at("PATCH", "/products/:", (*app).signedIn, (*app).admin, (*app).updateProduct),
	at("DELETE", "/products/:", (*app).signedIn, (*app).admin, (*app).deleteProduct),
	at("GET", "/cart", (*app).signedIn, (*app).showCart),
	at("PUT", "/cart/items/:", (*app).signedIn, (*app).putCartItem),
	at("DELETE", "/cart/items/:", (*app).signedIn, (*app).deleteCartItem),
	at("POST", "/orders", (*app).signedIn, (*app).createOrder),
	at("GET", "/orders", (*app).signedIn, (*app).listOrders),
	at("GET", "/orders/:", (*app).signedIn, (*app).getOrder),
	at("POST", "/orders/:/cancel", (*app).signedIn, (*app).cancelOrder),
}

// match works like Express: upper and lower case are the same, and a slash at
// the end doesn't matter. The path is compared before it is decoded.
func (t route) match(method, path string) (param string, ok bool) {
	if t.method != method && (t.method != http.MethodGet || method != http.MethodHead) {
		return "", false
	}
	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
	if len(parts) != len(t.path) {
		return "", false
	}
	for i, p := range t.path {
		if p == ":" && parts[i] != "" {
			param = parts[i]
		} else if !strings.EqualFold(p, parts[i]) {
			return "", false
		}
	}
	return param, true
}

func (a *app) routes() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		r := &request{Request: hr, w: w}
		if err := a.serve(r); err != nil {
			fail(w, err)
		}
	})
}

func (a *app) serve(r *request) (err error) {
	if r.parsed, err = readJSON(r.Request); err != nil {
		return err
	}
	path, _, _ := strings.Cut(r.RequestURI, "?")
	for _, t := range table {
		param, ok := t.match(r.Method, path)
		if !ok {
			continue
		}
		if r.id, err = url.PathUnescape(param); err != nil || !utf8.ValidString(r.id) {
			return problem{status: http.StatusBadRequest, message: "bad request"}
		}
		for _, step := range t.steps {
			if err := step(a, r); err != nil {
				return err
			}
		}
		return nil
	}
	return problem{status: http.StatusNotFound, message: "no such page"}
}

func (a *app) healthz(r *request) error {
	if _, err := a.db.Exec(r.Context(), "SELECT 1"); err != nil {
		return err
	}
	r.send(http.StatusOK, map[string]string{"status": "ok"})
	return nil
}
