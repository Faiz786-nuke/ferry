package main

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

type request struct {
	*http.Request
	w     http.ResponseWriter
	param string
	query map[string]any
	body  any
	raw   map[string]json.RawMessage // the fields of a JSON object, unread
}

type service struct {
	*app
	mu     sync.Mutex
	counts map[string]any // a number, or a text: see vote
}

type route struct {
	method string
	path   *regexp.Regexp
	handle func(*service, *request) error
}

// Upper and lower case are the same, and a slash at the end doesn't matter.
func at(method, path string, h func(*service, *request) error) route {
	return route{method, regexp.MustCompile("^(?i:" + path + ")/?$"), h}
}

var table = []route{
	at("GET", `/accounts/(\d+)`, (*service).account),
	at("PATCH", `/accounts/(\d+)`, (*service).updateAccount),
	at("POST", `/shorten`, (*service).shorten),
	at("POST", `/password`, (*service).password),
	at("GET", `/search`, (*service).search),
	at("POST", `/price`, (*service).price),
	at("GET", `/hello`, (*service).hello),
	at("GET", `/votes`, (*service).votes),
	at("POST", `/votes/([^/]+)`, (*service).vote),
	at("GET", `/go`, (*service).redirect),
}

func (a *app) routes() http.Handler {
	s := &service{app: a, counts: map[string]any{}}
	return http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		r := &request{Request: hr, w: w}
		if err := s.serve(r); err != nil {
			r.fail(err)
		}
	})
}

func (s *service) serve(r *request) (err error) {
	path, query, _ := strings.Cut(r.RequestURI, "?")
	if r.query, err = parseQuery(query, qsOptions{depth: 5, arrayLimit: 1000}); err != nil {
		return err
	}
	if err := r.readBody(); err != nil {
		return err
	}
	var allowed []string
	for _, t := range table {
		m := t.path.FindStringSubmatch(path)
		if m == nil {
			continue
		}
		if len(m) > 1 {
			if r.param, err = unescapePath(m[1]); err != nil {
				return err // for every method
			}
		}
		if r.Method == t.method || r.Method == http.MethodHead && t.method == http.MethodGet {
			return t.handle(s, r)
		}
		allowed = append(allowed, t.method)
		if t.method == http.MethodGet {
			allowed = append(allowed, http.MethodHead)
		}
	}
	if r.Method == http.MethodOptions && len(allowed) > 0 {
		list := strings.Join(allowed, ",")
		r.w.Header().Set("Allow", list)
		return r.send(http.StatusOK, htmlType, list)
	}
	r.page(http.StatusNotFound, "Cannot "+r.Method+" "+encodeURL(path))
	return nil
}
