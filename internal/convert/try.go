package convert

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"ferry/internal/compare"
	"ferry/internal/convert/sandbox"
	"ferry/internal/convert/target"
	"ferry/internal/convert/trace"
)

// Result is what a check found for one route.
type Result struct {
	Requests, Hidden int
	// Failed lists the visible requests that differ. HiddenFailed only counts.
	Failed       []int
	HiddenFailed int
	// HiddenIn says which parts differ in hidden requests, such as "body".
	HiddenIn []string
}

func (r Result) ok() bool { return r.Requests > 0 && len(r.Failed) == 0 && r.HiddenFailed == 0 }

// judge sorts the differences by route.
func judge(cases []Case, diffs [][]compare.Difference, routes int) []Result {
	out := make([]Result, routes)
	for i, c := range cases {
		r := &out[c.Route]
		r.Requests++
		if c.Hidden {
			r.Hidden++
		}
		switch {
		case len(diffs[i]) == 0:
		case c.Hidden:
			r.HiddenFailed++
			if part := diffs[i][0].Path[0]; !strings.Contains(strings.Join(r.HiddenIn, " "), part) {
				r.HiddenIn = append(r.HiddenIn, part)
			}
		default:
			r.Failed = append(r.Failed, i)
		}
	}
	return out
}

// current is the route that the next task is about: the first one in the order
// of the requests, because later requests often need rows from earlier ones.
func (s *State) current() int {
	for _, c := range s.facts.Cases {
		if s.Routes[c.Route].open() {
			return c.Route
		}
	}
	return -1
}

// Try builds the new service, compares it, and explains what is wrong. It
// returns true if the current route is done.
func (s *State) Try(ctx context.Context, w io.Writer) (done bool, err error) {
	if _, err := s.project(ctx); err != nil {
		return false, err
	}
	cur := s.current()
	files, err := s.lang().Read(s.New)
	if err != nil {
		return false, err
	}
	box, err := sandbox.Open(ctx, s.lang().Images()...)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, box.Close()) }()
	s.Checks++
	fail := func(why string) (bool, error) {
		for _, r := range s.Routes {
			r.Matches = false
		}
		s.count(w, cur, why)
		return false, s.save()
	}
	built, err := s.lang().Build(ctx, box, files)
	var be *target.BuildError
	if errors.As(err, &be) {
		return fail(be.Error())
	}
	if err != nil {
		return false, err
	}
	if err := box.Template(ctx, s.facts.Schema, trace.Prepare); err != nil {
		return false, err
	}
	db, err := box.Database(ctx)
	if err != nil {
		return false, err
	}
	v, err := built.Start(ctx, box, s.Config.Env, s.Config.DatabaseEnv, db.AppURL)
	var se *sandbox.StartError
	if errors.As(err, &se) && ctx.Err() == nil {
		return fail(se.Reason)
	}
	if err != nil {
		return false, err
	}
	defer v.Stop()
	tr, err := trace.Run(ctx, v.URL, db.Admin, s.requests())
	if err != nil {
		return false, err
	}
	diffs, err := trace.Compare(s.facts.Trace, tr, s.facts.Volatile)
	if err != nil {
		return false, err
	}
	return s.record(w, cur, judge(s.facts.Cases, diffs, len(s.Routes)), diffs, tr)
}

func (s *State) count(w io.Writer, cur int, why string) {
	fmt.Fprintln(w, why)
	if cur < 0 {
		return
	}
	r := s.Routes[cur]
	if r.Tries++; r.Tries >= maxTries {
		r.Skipped = fmt.Sprintf("still different after %d tries", r.Tries)
		fmt.Fprintf(w, "\n%s: %s, so it stays on the old service. Go on with: ferry convert next\n", r.name(), r.Skipped)
		return
	}
	fmt.Fprintf(w, "\nTry %d of %d for %s.\n", r.Tries, maxTries, r.name())
}

func (s *State) record(w io.Writer, cur int, rs []Result, diffs [][]compare.Difference, tr trace.Trace) (bool, error) {
	for i, r := range s.Routes {
		r.Matches = r.Skipped == "" && rs[i].ok()
		r.Written = r.Written || r.Matches
		switch {
		case r.Skipped != "" || rs[i].Requests == 0:
			continue
		case r.Matches:
			fmt.Fprintf(w, "same       %s (%d requests)\n", r.name(), rs[i].Requests)
		case r.Written:
			fmt.Fprintf(w, "BROKEN     %s matched before and doesn't now\n", r.name())
		case i == cur:
			fmt.Fprintf(w, "different  %s\n", r.name())
		default:
			fmt.Fprintf(w, "to do      %s\n", r.name())
		}
	}
	shown := cur
	if cur < 0 || s.Routes[cur].Matches { // repair what broke before going on
		shown = slices.IndexFunc(s.Routes, func(r *RouteState) bool { return r.Written && r.open() })
	}
	if shown < 0 {
		fmt.Fprintln(w, "\nGo on with: ferry convert next")
		return true, s.save()
	}
	r := rs[shown]
	s.madeFirst(r.Failed)
	var b strings.Builder
	for n, i := range r.Failed {
		if n == 5 {
			fmt.Fprintf(&b, "\n...and %d more requests\n", len(r.Failed)-n)
			break
		}
		s.explain(&b, i, diffs[i], tr.Steps[i])
	}
	if len(r.Failed) == 0 {
		fmt.Fprintf(&b, "\nEvery visible request gives the same answer, but %d of %d hidden ones don't (in the %s). The new code fits the examples and not the old code. Read the old code again.\n",
			r.HiddenFailed, r.Hidden, strings.Join(r.HiddenIn, " and "))
	}
	s.count(w, shown, b.String())
	return false, s.save()
}

// rank puts the status first, because it often explains the rest.
func rank(d compare.Difference) int {
	return slices.Index([]string{"rows", "header", "body", "status"}, d.Path[0]) * -1
}

// explain shows a difference. Values are shown for made-up requests only.
func (s *State) explain(w io.Writer, i int, ds []compare.Difference, got trace.Step) {
	c := s.facts.Cases[i]
	if c.Made {
		fmt.Fprintf(w, "\nRequest %d: %s %s", i+1, c.Method, c.Path)
		if len(c.Body) > 0 {
			fmt.Fprintf(w, " with %s", short(string(c.Body), 300))
		}
		fmt.Fprintln(w)
	} else {
		fmt.Fprintf(w, "\nRequest %d: %s, recorded, so its values aren't shown\n", i+1, s.Routes[c.Route].name())
	}
	slices.SortStableFunc(ds, func(a, b compare.Difference) int { return rank(a) - rank(b) })
	if ds[0].Path[0] == "status" && c.Made { // the rest follows from it
		old := s.facts.Trace.Steps[i]
		fmt.Fprintf(w, "  old: %d %s\n  new: %d %s\n", old.Status, show(old.At([]string{"body"})), got.Status, show(got.At([]string{"body"})))
		return
	}
	for n, d := range ds {
		if n == 6 {
			fmt.Fprintf(w, "  ...and %d more differences\n", len(ds)-n)
			break
		}
		fmt.Fprintf(w, "  %s", d)
		if c.Made {
			fmt.Fprintf(w, "\n    old: %s\n    new: %s", show(s.facts.Trace.Steps[i].At(d.Path)), show(got.At(d.Path)))
		}
		fmt.Fprintln(w)
	}
}
