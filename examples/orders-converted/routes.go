package main

import (
	"net/http"
	"regexp"
	"strings"
)

const contentType = "application/json"

type problem struct {
	Error string `json:"error"`
}

var orderPath = regexp.MustCompile(`^/orders/(\d{1,15})$`)

// routes doesn't use http.ServeMux, which would redirect and answer 405.
func (a *app) routes() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := pathname(r.RequestURI)
		id := ""
		if m := orderPath.FindStringSubmatch(p); m != nil {
			id = m[1]
		}
		switch {
		case r.Method == http.MethodGet && p == "/healthz":
			sendJSON(w, http.StatusOK, contentType, struct {
				OK bool `json:"ok"`
			}{true})
		case r.Method == http.MethodPost && p == "/orders":
			a.createOrder(w, r)
		case r.Method == http.MethodGet && p == "/orders":
			a.listOrders(w, r)
		case r.Method == http.MethodGet && id != "":
			a.getOrder(w, r, id)
		case r.Method == http.MethodPatch && id != "":
			a.updateOrder(w, r, id)
		default:
			sendJSON(w, http.StatusNotFound, contentType, problem{"not found"})
		}
	})
}

// pathname is what new URL(req.url, "http://x").pathname gives: "\" is "/", dot
// segments are resolved, and after "//" comes the name of a host.
func pathname(target string) string {
	p, _, _ := strings.Cut(target, "?")
	p = strings.ReplaceAll(p, `\`, "/")
	if strings.HasPrefix(p, "//") {
		_, rest, _ := strings.Cut(strings.TrimLeft(p, "/"), "/")
		p = "/" + rest
	}
	var out []string
	parts := strings.Split(p, "/")[1:]
	for i, s := range parts {
		last := i == len(parts)-1
		switch strings.ReplaceAll(strings.ToLower(s), "%2e", ".") {
		case "..":
			out = out[:max(len(out)-1, 0)]
		case ".":
		default:
			out = append(out, s)
			continue
		}
		if last {
			out = append(out, "")
		}
	}
	return "/" + strings.Join(out, "/")
}
