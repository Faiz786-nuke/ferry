package trail

import (
	"strings"
	"testing"

	"ferry/internal/migration"
)

func TestParent(t *testing.T) {
	const id = "4bf92f3577b34da6a3ce929d0e0e4736"
	for h, want := range map[string]struct {
		id      string
		sampled bool
	}{
		"00-" + id + "-00f067aa0ba902b7-01":                      {id, true},
		"00-" + id + "-00f067aa0ba902b7-00":                      {id, false},
		"cc-" + id + "-00f067aa0ba902b7-01-later":                {id, true},
		"ff-" + id + "-00f067aa0ba902b7-01":                      {},
		"00-" + strings.Repeat("0", 32) + "-00f067aa0ba902b7-01": {},
		"00-" + strings.ToUpper(id) + "-00f067aa0ba902b7-01":     {},
		"": {}, "junk": {},
	} {
		if got, sampled := Parent(h); got != want.id || sampled != want.sampled {
			t.Errorf("%q: %q %v", h, got, sampled)
		}
	}
}

func TestValid(t *testing.T) {
	routes := []migration.Route{{Method: "GET", Path: "/orders/{id}"}}
	good := Record{ID: "abcdefgh", Method: "GET", Route: "/orders/{id}", Status: 200, Service: "new", Kept: Slowest, Version: 3, Why: Share, Weight: 10,
		Tries: []Try{{New: true, Took: 5, Status: 200}}}
	if !good.Valid(routes) {
		t.Fatal("refused")
	}
	for name, edit := range map[string]func(*Record){
		"a path":     func(r *Record) { r.Route = "/orders/7" },
		"method":     func(r *Record) { r.Method = "POST" },
		"ID":         func(r *Record) { r.ID = "<script>" },
		"trace":      func(r *Record) { r.TraceID = "x" },
		"service":    func(r *Record) { r.Service = "other" },
		"reason":     func(r *Record) { r.Kept = "" },
		"time":       func(r *Record) { r.Took = -1 },
		"try":        func(r *Record) { r.Tries = []Try{{Failure: "x"}} },
		"difference": func(r *Record) { r.Compared = &Comparison{Differences: []string{"a\x00"}} },
	} {
		r := good
		edit(&r)
		if r.Valid(routes) {
			t.Errorf("accepted another %s", name)
		}
	}
	other := good
	other.Method, other.Route = "BREW", Unlisted
	if !other.Valid(routes) {
		t.Error("refused a request that matches no route")
	}
}
