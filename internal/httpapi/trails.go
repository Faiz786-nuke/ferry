package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ferry/internal/migration"
	"ferry/internal/store"
	"ferry/internal/trail"
)

func (s *Server) proxyRequests(w http.ResponseWriter, r *http.Request, c *call) error {
	var in trail.Message
	if err := decode(w, r, &in); err != nil {
		return err
	}
	m, err := s.Store.Migration(r.Context(), c.project, r.URL.Query().Get("migration"))
	if err != nil {
		return err
	}
	bad := !proxyIDRe.MatchString(in.ProxyID) || len(in.Requests) == 0 || len(in.Requests) > trail.MaxMessage
	for _, x := range in.Requests {
		bad = bad || !x.Valid(m.Spec.Routes) || x.Version > m.Version || in.Sent.Sub(x.At).Abs() > 24*time.Hour
	}
	if bad {
		return badRequest("the requests have impossible values")
	}
	if err := s.Store.SaveTrails(r.Context(), m.ID, in); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

// Requests are the kept ones of a migration.
type Requests struct {
	Counts   map[string]int `json:"counts"`
	Requests []trail.Record `json:"requests"`
}

const requestsShown = 100

func (s *Server) requestsOf(r *http.Request, project, id string, kinds []string) (m migration.Migration, out Requests, err error) {
	if m, err = s.Store.Migration(r.Context(), project, id); err != nil {
		return m, out, err
	}
	if out.Counts, err = s.Store.TrailCounts(r.Context(), m.ID); err != nil {
		return m, out, err
	}
	out.Requests, err = s.Store.Trails(r.Context(), m.ID, kinds, requestsShown)
	return m, out, err
}

func (s *Server) listRequests(w http.ResponseWriter, r *http.Request, c *call) error {
	kinds := r.URL.Query()["kept"]
	_, out, err := s.requestsOf(r, c.project, r.PathValue("id"), kinds)
	if err != nil {
		return err
	}
	return reply(w, 200, out)
}

// Trail is everything Ferry knows about one ID: of a user's request, of a
// trace, of an API request or of a worker step.
type Trail struct {
	ID       string        `json:"id"`
	Requests []Traced      `json:"requests"`
	Changes  []store.Event `json:"changes"` // that this ID made itself
}

// Traced is a request with the change that sent it where it went.
type Traced struct {
	trail.Record
	Explained string       `json:"explained"`
	Cause     *store.Event `json:"cause,omitempty"`
}

func (s *Server) trailOf(r *http.Request, project, id, request string) (m migration.Migration, t Trail, err error) {
	if m, err = s.Store.Migration(r.Context(), project, id); err != nil {
		return m, t, err
	}
	t = Trail{ID: request, Requests: []Traced{}}
	if !trail.ValidID(request) {
		return m, t, store.ErrNotFound
	}
	rs, err := s.Store.Trail(r.Context(), m.ID, request)
	if err != nil {
		return m, t, err
	}
	for _, x := range rs {
		e, err := s.Store.EventAt(r.Context(), m.ID, x.Version)
		if err != nil {
			return m, t, err
		}
		t.Requests = append(t.Requests, Traced{x, x.Reason(), e})
	}
	if t.Changes, err = s.Store.EventsBy(r.Context(), m.ID, request); err != nil {
		return m, t, err
	}
	if len(t.Requests) == 0 && len(t.Changes) == 0 {
		err = errNotKept
	}
	return m, t, err
}

var errNotKept = &apiError{Status: 404, Code: "not_kept", Title: "Ferry didn't keep this request",
	Detail: "It keeps those that failed, were repeated, differed, had to wait or were traced, and the slowest of each second, for up to 7 days. The log of ferry-proxy has a line for every request: search it for the ID."}

func (s *Server) getTrail(w http.ResponseWriter, r *http.Request, c *call) error {
	_, t, err := s.trailOf(r, c.project, r.PathValue("id"), r.PathValue("request"))
	if err != nil {
		return err
	}
	return reply(w, 200, t)
}

// Text writes it for a terminal.
func (t Trail) Text() string {
	var b strings.Builder
	for _, r := range t.Requests {
		fmt.Fprintf(&b, "%s  %s  %s\n%s with status %d after %s.\n\n", r.At.Local().Format(time.DateTime), r.ID, r.Name(), r.Result(), r.Status, micros(r.Took))
		for _, e := range r.Events() {
			mark := " "
			if e.Bad {
				mark = "!"
			}
			fmt.Fprintf(&b, "%s %9s  +%-9s %s: %s\n", mark, micros(e.Start), micros(e.Took), e.What, printable(e.Detail))
		}
		fmt.Fprintf(&b, "\nWhy: %s\n", r.Explained)
		if r.Cause != nil {
			what, _, _ := describe(*r.Cause)
			fmt.Fprintf(&b, "Decided by %s on %s (version %d): %s\n", r.Cause.Actor, r.Cause.At.Local().Format(time.DateTime), r.Version, printable(what))
			if r.Cause.RequestID != "" {
				fmt.Fprintf(&b, "Logged as %s\n", r.Cause.RequestID)
			}
		}
		if r.TraceID != "" {
			fmt.Fprintf(&b, "Trace %s\n", r.TraceID)
		}
		b.WriteByte('\n')
	}
	for _, e := range t.Changes {
		what, _, _ := describe(e)
		fmt.Fprintf(&b, "%s  %s changed the migration: %s\n", e.At.Local().Format(time.DateTime), e.Actor, printable(what))
	}
	return b.String()
}

// micros writes a time as people read it.
func micros(us int64) string {
	switch {
	case us >= 1_000_000:
		return fmt.Sprintf("%.2f s", float64(us)/1e6)
	case us >= 100_000:
		return fmt.Sprintf("%.0f ms", float64(us)/1e3)
	case us >= 10_000:
		return fmt.Sprintf("%.1f ms", float64(us)/1e3)
	}
	return fmt.Sprintf("%.2f ms", float64(us)/1e3)
}

// trailKinds are the views of the list.
var trailKinds = []struct {
	Key, Name string
	Kinds     []string
}{
	{"", "All", nil},
	{"problems", "Problems", []string{trail.Failed, trail.Retried, trail.Differs}},
	{"waited", "Waited", []string{trail.Waited}},
	{"traced", "Traced", []string{trail.Asked}},
	{"slowest", "Slowest", []string{trail.Slowest}},
}

var keptText = map[string]struct{ Name, Tone, Icon string }{
	trail.Failed: {"Failed", "error", "cross"}, trail.Retried: {"Saved by the old service", "warn", "back"}, trail.Differs: {"Answers differ", "warn", "diff"},
	trail.Waited: {"Waited", "active", "clock"}, trail.Asked: {"Traced", "idle", "search"}, trail.Slowest: {"Slowest", "idle", "pulse"},
}

type requestsView struct {
	Show  string
	Kinds []kindLink
	Rows  []requestRow
	Total int
}

type kindLink struct {
	Key, Name string
	Count     int
}

type requestRow struct {
	trail.Record
	Name, Tone, Icon string
}

func (s *Server) pageRequests(w http.ResponseWriter, r *http.Request, c *call) error {
	if id := strings.TrimSpace(r.URL.Query().Get("id")); id != "" {
		if p, _ := trail.Parent(id); p != "" { // somebody pasted the whole header
			id = p
		}
		if !trail.ValidID(id) {
			return badRequest("That isn't a request ID. Ferry puts it into the X-Request-Id header of every answer.")
		}
		m, err := s.Store.Migration(r.Context(), c.project, r.PathValue("id"))
		if err != nil {
			return err
		}
		http.Redirect(w, r, "/p/"+m.ProjectID+"/m/"+m.ID+"/requests/"+url.PathEscape(id), http.StatusSeeOther)
		return nil
	}
	v := requestsView{Show: r.URL.Query().Get("show")}
	var kinds []string
	known := false
	for _, k := range trailKinds {
		if k.Key == v.Show {
			kinds, known = k.Kinds, true
		}
	}
	if !known {
		return store.ErrNotFound
	}
	m, rs, err := s.requestsOf(r, c.project, r.PathValue("id"), kinds)
	if err != nil {
		return err
	}
	for _, k := range trailKinds {
		l := kindLink{Key: k.Key, Name: k.Name}
		for _, x := range k.Kinds {
			l.Count += rs.Counts[x]
		}
		v.Total += l.Count
		v.Kinds = append(v.Kinds, l)
	}
	v.Kinds[0].Count = v.Total
	for _, x := range rs.Requests {
		t := keptText[x.Kept]
		v.Rows = append(v.Rows, requestRow{x, t.Name, t.Tone, t.Icon})
	}
	return s.renderMigration(w, r, c, 200, "requests", m, "Requests", v)
}

type trailView struct {
	ID       string
	Requests []tracedView
	Changes  []activityView
}

type tracedView struct {
	Traced
	Tone   string
	Bars   []barView
	Scale  int64
	Answer float64 // when the user had the answer, in percent of the scale
	Cause  *activityView
}

type barView struct {
	trail.Event
	X, Width float64 // percent
}

func (s *Server) pageTrail(w http.ResponseWriter, r *http.Request, c *call) error {
	m, t, err := s.trailOf(r, c.project, r.PathValue("id"), r.PathValue("request"))
	if err != nil {
		return err
	}
	event := func(e store.Event) activityView {
		v := activityView{At: e.At, Actor: e.Actor}
		v.What, v.Icon, v.Tone = describe(e)
		return v
	}
	v := trailView{ID: t.ID}
	for _, x := range t.Requests {
		tv := tracedView{Traced: x, Tone: "good", Scale: max(1, x.Took)}
		if x.Status >= 500 || x.Status == 0 {
			tv.Tone = "error"
		} else if x.Bad() {
			tv.Tone = "warn"
		}
		es := x.Events()
		for _, e := range es {
			tv.Scale = max(tv.Scale, e.Start+e.Took)
		}
		at := func(us int64) float64 { return 100 * float64(us) / float64(tv.Scale) }
		for _, e := range es {
			b := barView{Event: e, X: at(e.Start), Width: max(.6, at(e.Took))}
			b.X = min(b.X, 100-b.Width)
			tv.Bars = append(tv.Bars, b)
		}
		tv.Answer = at(x.Took)
		if x.Cause != nil {
			e := event(*x.Cause)
			tv.Cause = &e
		}
		v.Requests = append(v.Requests, tv)
	}
	for _, e := range t.Changes {
		v.Changes = append(v.Changes, event(e))
	}
	return s.renderMigration(w, r, c, 200, "trail", m, "Requests", v)
}
