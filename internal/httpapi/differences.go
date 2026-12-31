package httpapi

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"ferry/internal/migration"
	"ferry/internal/store"
)

// Differences says where the answers of the two services differ, and how.
type Differences struct {
	Name       string               `json:"name"`
	Phase      migration.Phase      `json:"phase"`
	Limit      float64              `json:"max_mismatch_ratio"`
	Compared   int64                `json:"compared"`
	Mismatched int64                `json:"mismatched"`
	Since      time.Time            `json:"since,omitzero"`
	Routes     []store.RouteAnswers `json:"routes"`
	// NotCompared lists routes that change something, so they can't be sent twice.
	NotCompared []string `json:"not_compared"`
}

func newDifferences(m migration.Migration, rs []store.RouteAnswers) Differences {
	d := Differences{Name: m.Name, Phase: m.Phase, Limit: m.Spec.Shadow.MaxMismatchRatio, Routes: rs, NotCompared: []string{}}
	if rs == nil {
		d.Routes = []store.RouteAnswers{}
	}
	for _, r := range rs {
		d.Compared, d.Mismatched = d.Compared+r.Compared, d.Mismatched+r.Mismatched
		if d.Since.IsZero() || r.Since.Before(d.Since) {
			d.Since = r.Since
		}
	}
	for _, r := range m.Spec.Routes {
		if !r.ReadOnly && !r.StayOnOld {
			d.NotCompared = append(d.NotCompared, r.Method+" "+r.Path)
		}
	}
	return d
}

// Text writes it for a terminal.
func (d Differences) Text() string {
	title, detail, _ := d.Headline()
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\n%s\n", d.Name, title, detail)
	for _, r := range d.Routes {
		fmt.Fprintf(&b, "\n%s: %s of %s differ\n", r.Route, num(r.Mismatched), num(r.Compared))
		for _, k := range r.Differences {
			fmt.Fprintf(&b, "  %6s  %s\n", num(k.Answers), printable(k.Kind))
		}
	}
	for _, r := range d.NotCompared {
		fmt.Fprintf(&b, "\n%s: not compared, because it changes something\n", r)
	}
	return b.String()
}

// printable keeps field names from another service from controlling a terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}

// Headline sums it up in a sentence.
func (d Differences) Headline() (title, detail, tone string) {
	switch {
	case d.Compared == 0:
		detail = "Ferry compares the answers of both services from the moment someone starts the migration."
		if d.Phase != migration.Draft {
			detail = "Results appear as soon as someone reads something on a route that is compared."
		}
		return "No answers compared yet", detail, "idle"
	case d.Mismatched == 0:
		return "All answers match", num(d.Compared) + " answers of the old and the new service were the same.", "good"
	}
	title = fmt.Sprintf("%s of %s answers differ", num(d.Mismatched), num(d.Compared))
	if share := float64(d.Mismatched) / float64(d.Compared); share > d.Limit {
		return title, fmt.Sprintf("That is %.2f%%, and the limit is %.2f%%. No user moves to the new service until this is fixed.", share*100, d.Limit*100), "error"
	}
	return title, fmt.Sprintf("That is within the limit of %.2f%%. Check that each difference below is harmless.", d.Limit*100), "warn"
}

func (s *Server) differences(r *http.Request, project, id string) (m migration.Migration, d Differences, err error) {
	if m, err = s.Store.Migration(r.Context(), project, id); err != nil {
		return m, d, err
	}
	rs, err := s.Store.Answers(r.Context(), m.ID)
	return m, newDifferences(m, rs), err
}

func (s *Server) getDifferences(w http.ResponseWriter, r *http.Request, c *call) error {
	_, d, err := s.differences(r, c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	return reply(w, 200, d)
}

type differencesView struct {
	D                   Differences
	Title, Detail, Tone string
	Routes              []answersView
}

// answersView is one route with its differences.
type answersView struct {
	Method, Path         string
	Compared, Mismatched int64
	Kinds                []kindView
	Ignored, Form        []string // the rules of the route
}

type kindView struct {
	store.Difference
	Share float64 // of the answers of the route that differ, in percent
	Field string  // that could be allowed to change by itself
}

func (s *Server) pageDifferences(w http.ResponseWriter, r *http.Request, c *call) error {
	m, d, err := s.differences(r, c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	v := differencesView{D: d}
	v.Title, v.Detail, v.Tone = d.Headline()
	for _, a := range d.Routes {
		av := answersView{Compared: a.Compared, Mismatched: a.Mismatched}
		av.Method, av.Path, _ = strings.Cut(a.Route, " ")
		if i := slices.IndexFunc(m.Spec.Routes, func(x migration.Route) bool { return x.Method == av.Method && x.Path == av.Path }); i >= 0 {
			av.Ignored, av.Form = m.Spec.Routes[i].IgnoreFields, m.Spec.Routes[i].FormFields
		}
		for _, k := range a.Differences {
			kv := kindView{Difference: k, Share: min(100, 100*float64(k.Answers)/float64(max(1, a.Mismatched)))}
			if f, ok := strings.CutSuffix(k.Kind, " differs"); ok && f != "body" && !strings.HasPrefix(f, "header ") {
				kv.Field = f
			}
			av.Kinds = append(av.Kinds, kv)
		}
		v.Routes = append(v.Routes, av)
	}
	return s.renderMigration(w, r, c, 200, "differences", m, "Differences", v)
}
