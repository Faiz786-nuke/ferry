// Package trail describes the way of a single request through Ferry: where it
// went, why, and how long each part took. It never holds a path, a header or a
// body, because those can be personal.
package trail

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"ferry/internal/migration"
)

// Why a request went to a service.
const (
	Stays    = "stays"    // its route stays on the old service
	Nobody   = "nobody"   // nobody uses the new service yet
	Everyone = "everyone" // everybody does
	Share    = "share"    // the user's position decides
	Stopped  = "stopped"  // the proxy stopped using the new service by itself
)

// Why a request was kept, the most important first.
const (
	Failed  = "failed"
	Retried = "retried"
	Differs = "differs"
	Waited  = "waited"
	Asked   = "asked" // the caller is tracing it
	Slowest = "slowest"
)

// Reasons lists why requests are kept.
var Reasons = []string{Failed, Retried, Differs, Waited, Asked, Slowest}

// Unlisted stands for every path that no route of the migration matches.
const Unlisted = "(not listed)"

// Record is one request.
type Record struct {
	ID      string    `json:"id"` // the value of X-Request-Id
	TraceID string    `json:"trace_id,omitempty"`
	At      time.Time `json:"at"`
	Method  string    `json:"method"`
	Route   string    `json:"route"` // the pattern, not the path
	Status  int       `json:"status"`
	Service string    `json:"service"` // old, new, or old_after_retry
	Kept    string    `json:"kept"`
	// Version of the migration that decided where the request goes.
	Version int64  `json:"version"`
	Why     string `json:"why"`
	Weight  int    `json:"weight"` // percent of users on the new service
	// Position is the user's stable place from 0 to 99. Below Weight means new.
	Position int         `json:"position"`
	Waited   int64       `json:"waited_us"`
	Took     int64       `json:"took_us"`
	Tries    []Try       `json:"tries"`
	Compared *Comparison `json:"compared,omitempty"`
}

// Try is one call to a service. Times are in microseconds after the start.
type Try struct {
	New     bool   `json:"new"`
	Start   int64  `json:"start_us"`
	Took    int64  `json:"took_us"`
	Status  int    `json:"status,omitempty"`
	Failure string `json:"failure,omitempty"` // connection, status or body
}

// Comparison is what happened afterwards, when the user had the answer.
type Comparison struct {
	Start       int64    `json:"start_us"`
	Took        int64    `json:"took_us"`
	Tries       int      `json:"tries"`
	Differences []string `json:"differences,omitempty"`
}

// Message is what a proxy sends.
type Message struct {
	ProxyID  string    `json:"proxy_id"`
	Sent     time.Time `json:"sent"` // by the proxy's clock, which can be wrong
	Requests []Record  `json:"requests"`
}

// MaxMessage is how many requests fit into one message.
const MaxMessage = 100

// ValidID reports whether a text can be a request ID.
func ValidID(s string) bool {
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// Parent reads the header of the W3C Trace Context standard.
func Parent(h string) (traceID string, sampled bool) {
	if len(h) < 55 || h[2] != '-' || h[35] != '-' || h[52] != '-' || h[:2] == "ff" || h[3:35] == strings.Repeat("0", 32) || !hex(h[3:35]) || !hex(h[53:55]) {
		return "", false
	}
	return h[3:35], strings.IndexByte("13579bdf", h[54]) >= 0
}

func hex(s string) bool {
	for _, c := range []byte(s) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Valid reports whether a proxy can have sent this for these routes.
func (r Record) Valid(routes []migration.Route) bool {
	const day = int64(24 * time.Hour / time.Microsecond)
	span := func(start, took int64) bool { return start >= 0 && start <= day && took >= 0 && took <= day }
	in := func(s string, all ...string) bool {
		for _, a := range all {
			if s == a {
				return true
			}
		}
		return false
	}
	known := r.Route == Unlisted
	for _, x := range routes {
		known = known || r.Route == x.Path && r.Method == x.Method
	}
	ok := known && ValidID(r.ID) && (r.TraceID == "" || len(r.TraceID) == 32 && hex(r.TraceID)) && len(r.Method) <= 20 && printable(r.Method) &&
		r.Status >= 0 && r.Status < 1000 && in(r.Service, "old", "new", "old_after_retry") && in(r.Kept, Reasons...) &&
		in(r.Why, Stays, Nobody, Everyone, Share, Stopped) && r.Version > 0 && r.Weight >= 0 && r.Weight <= 100 && r.Position >= 0 && r.Position < 100 &&
		span(r.Waited, r.Took) && len(r.Tries) <= 2
	for _, t := range r.Tries {
		ok = ok && span(t.Start, t.Took) && t.Status >= 0 && t.Status < 1000 && in(t.Failure, "", "connection", "status", "body")
	}
	if c := r.Compared; c != nil {
		ok = ok && span(c.Start, c.Took) && c.Tries >= 0 && c.Tries <= 3 && len(c.Differences) <= 50
		for _, d := range c.Differences {
			ok = ok && len(d) <= 1000 && printable(d)
		}
	}
	return ok
}

func printable(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

// Name of the route, for people.
func (r Record) Name() string { return r.Method + " " + r.Route }

// Bad reports whether the request shows a problem.
func (r Record) Bad() bool { return r.Kept == Failed || r.Kept == Retried || r.Kept == Differs }

// Reason says why the request went where it did.
func (r Record) Reason() string {
	switch r.Why {
	case Stays:
		return "This route stays on the old service."
	case Nobody:
		return "Nobody used the new service at that time."
	case Everyone:
		return "Everybody used the new service at that time."
	case Stopped:
		return "This proxy had stopped using the new service, because too many of its answers failed."
	}
	side := "the old service"
	if r.Position < r.Weight {
		side = "the new service"
	}
	return fmt.Sprintf("%d%% of the users were on the new service, which are positions 0 to %d. This user has position %d, so they get %s.", r.Weight, r.Weight-1, r.Position, side)
}

// Event is a part of the way, for a timeline.
type Event struct {
	What, Detail string
	Side         string // old, new or nothing
	Start, Took  int64  // microseconds
	Bad          bool
	After        bool // when the user already had the answer
}

// Events lists what happened, in order.
func (r Record) Events() (out []Event) {
	if r.Waited >= 1000 {
		out = append(out, Event{What: "Waited in Ferry", Detail: "A database switch was running. Ferry holds requests until it is over.", Took: r.Waited})
	}
	for _, t := range r.Tries {
		e := Event{What: "Old service", Side: "old", Start: t.Start, Took: t.Took, Detail: fmt.Sprintf("Answered with status %d.", t.Status), Bad: t.Failure != "" || t.Status >= 500}
		if t.New {
			e.What, e.Side = "New service", "new"
		}
		switch t.Failure {
		case "connection":
			e.Detail = "No answer: the connection failed."
		case "body":
			e.Detail = "The answer broke off in the middle."
		}
		if t.New && t.Failure != "" && len(r.Tries) > 1 {
			e.Detail += " Ferry didn't pass this on and asked the old service."
		}
		out = append(out, e)
	}
	if c := r.Compared; c != nil {
		e := Event{What: "Comparison", Side: "new", Start: c.Start, Took: c.Took, After: true, Detail: "The new service gave the same answer."}
		if len(c.Differences) > 0 {
			e.Bad, e.Detail = true, "The new service answered differently: "+strings.Join(c.Differences, ", ")+"."
		} else if c.Tries == 0 {
			e.Detail = "Not compared, because one of the services didn't answer or Ferry was busy."
		}
		out = append(out, e)
	}
	return out
}

// Result sums the request up in a sentence.
func (r Record) Result() string {
	switch {
	case r.Status == 499:
		return "The user left before the answer"
	case r.Service == "old_after_retry" && r.Status < 500:
		return "The new service failed, and the user got the old one's answer"
	case r.Status >= 500 || r.Status == 0:
		return "The user got an error"
	case r.Kept == Differs:
		return "Both services answered, but not the same"
	}
	return "The user got an answer"
}
