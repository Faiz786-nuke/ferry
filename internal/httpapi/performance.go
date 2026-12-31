package httpapi

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"ferry/internal/migration"
	"ferry/internal/perf"
	"ferry/internal/store"
)

// Performance compares the old service before the move with the new one after it.
type Performance struct {
	Name  string          `json:"name"`
	Phase migration.Phase `json:"phase"`
	// Stage is where the new service's figures come from: during, while it is
	// still being moved to, or after. It is empty without any.
	Stage  perf.Stage         `json:"stage,omitempty"`
	Before perf.Figures       `json:"before"`
	After  perf.Figures       `json:"after"`
	Change perf.Change        `json:"change,omitempty"` // of the time for 95% of the requests
	Routes []RoutePerformance `json:"routes"`
	// SwitchMS is how long the last database switch took, while new requests waited.
	SwitchMS int64           `json:"switch_ms,omitempty"`
	Notes    []string        `json:"notes"`
	Timeline []TimelinePoint `json:"timeline"`

	before, after perf.Results
}

// RoutePerformance compares one route. Route is empty for requests that match none.
type RoutePerformance struct {
	Route  string       `json:"route"`
	Before perf.Figures `json:"before"`
	After  perf.Figures `json:"after"`
	Change perf.Change  `json:"change,omitempty"`
}

// TimelinePoint is a stretch of time.
type TimelinePoint struct {
	At    time.Time    `json:"at"`
	Stage perf.Stage   `json:"stage"`
	Old   perf.Figures `json:"old"`
	New   perf.Figures `json:"new"`
}

type stageSum struct {
	perf.Results
	since, until time.Time
	routes       map[string]perf.Results
}

func (s *stageSum) add(m store.Measured) {
	s.Merge(m.Results)
	if s.since.IsZero() || m.Since.Before(s.since) {
		s.since = m.Since
	}
	if m.Until.After(s.until) {
		s.until = m.Until
	}
	if s.routes == nil {
		s.routes = map[string]perf.Results{}
	}
	s.routes[m.Route] = m.Results
}

func newPerformance(m migration.Migration, measured []store.Measured, points []store.PerformancePoint, steps []store.CutoverStep) Performance {
	type side struct {
		stage perf.Stage
		isNew bool
	}
	sums := map[side]*stageSum{}
	for _, r := range measured {
		k := side{r.Stage, r.New}
		if sums[k] == nil {
			sums[k] = &stageSum{}
		}
		sums[k].add(r)
	}
	get := func(s perf.Stage, isNew bool) stageSum {
		if x := sums[side{s, isNew}]; x != nil {
			return *x
		}
		return stageSum{}
	}
	p := Performance{Name: m.Name, Phase: m.Phase, Routes: []RoutePerformance{}, Notes: []string{}, Timeline: []TimelinePoint{}}
	note := func(format string, a ...any) { p.Notes = append(p.Notes, fmt.Sprintf(format, a...)) }

	old, during, after := get(perf.Before, false), get(perf.During, true), get(perf.After, true)
	oldTime := old.until.Sub(old.since)
	if old.Quantile(.5) == 0 {
		if both := get(perf.During, false); both.Requests > 0 {
			old, oldTime = both, 0
			note("The old service wasn't measured before the move, so its figures are from the time when both were in use.")
		}
	}
	var fresh stageSum
	var newTime time.Duration
	switch {
	case after.Quantile(.95) > 0 || (after.Requests > 0 && during.Requests == 0):
		fresh, newTime, p.Stage = after, after.until.Sub(after.since), perf.After
	case during.Requests > 0:
		fresh, p.Stage = during, perf.During
	}
	p.before, p.after = old.Results, fresh.Results
	p.Before, p.After = old.Figures(oldTime), fresh.Figures(newTime)
	p.Change = perf.Compare(p.Before.P95, p.After.P95)

	slower := 0
	for _, name := range routeNames(m, old, fresh) {
		b, a := old.routes[name], fresh.routes[name]
		r := RoutePerformance{Route: name, Before: b.Figures(oldTime), After: a.Figures(newTime)}
		if r.Change = perf.Compare(r.Before.P95, r.After.P95); r.Change == perf.Unknown {
			r.Change = perf.Compare(r.Before.P50, r.After.P50)
		}
		if r.Change == perf.Slower {
			slower++
		}
		p.Routes = append(p.Routes, r)
	}
	for _, x := range points {
		p.Timeline = append(p.Timeline, TimelinePoint{x.At, x.Stage, x.Old.Figures(0), x.New.Figures(0)})
	}
	if len(steps) > 0 {
		last, ok := steps[len(steps)-1].HoldID, true
		var sum int64
		for _, s := range steps {
			if s.HoldID == last {
				sum, ok = sum+s.TookMS, ok && s.OK
			}
		}
		if ok && m.OnNewData {
			p.SwitchMS = sum
		}
	}

	switch {
	case p.Stage == "":
	case m.Phase == migration.RolledBack:
		note("The migration was rolled back. The new service's figures are from the time before that.")
	case p.Stage == perf.During && m.Weight() < 100:
		note("The new service handles only part of the traffic, so this can still change.")
	case p.Stage == perf.During && m.Spec.Data != nil:
		note("The new service still uses the old database. The final figures come after the database switch.")
	}
	if b, a := p.Before, p.After; b.Requests > 0 && a.Requests > 0 {
		if a.ErrorRatio > b.ErrorRatio+m.Spec.Health.MaxErrorRatio {
			note("The new service fails more often: %.2f%% of requests instead of %.2f%%.", a.ErrorRatio*100, b.ErrorRatio*100)
		}
		if b.PerSecond > 0 && a.PerSecond > 0 {
			if d := a.PerSecond/b.PerSecond - 1; math.Abs(d) > .25 {
				word := "more"
				if d < 0 {
					word = "fewer"
				}
				note("The new service got %.0f%% %s requests per second than the old one did. That alone can change response times.", math.Abs(d)*100, word)
			}
		}
		if p.Change != perf.Slower && perf.Compare(b.P99, a.P99) == perf.Slower {
			change, _ := changeText(b.P99, a.P99)
			note("The slowest 1%% of requests got slower: %s.", change)
		}
		if slower > 0 && p.Change != perf.Slower {
			note("%d of %d routes got slower.", slower, len(p.Routes))
		}
	}
	return p
}

// routeNames lists the measured routes in the order of the configuration.
func routeNames(m migration.Migration, sums ...stageSum) (names []string) {
	for _, r := range m.Spec.Routes {
		names = append(names, r.Method+" "+r.Path)
	}
	known := len(names)
	for _, s := range sums {
		for n := range s.routes {
			if n != "" && !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
	}
	slices.Sort(names[known:])
	names = append(names, "")
	return slices.DeleteFunc(names, func(n string) bool {
		return !slices.ContainsFunc(sums, func(s stageSum) bool { return s.routes[n].Requests > 0 })
	})
}

func (s *Server) performance(r *http.Request, m migration.Migration) (p Performance, err error) {
	measured, err := s.Store.Performance(r.Context(), m.ID)
	if err != nil {
		return p, err
	}
	var requests int64
	for _, x := range measured {
		requests += x.Requests
	}
	// Fewer points for little traffic, so that each has enough requests.
	points, err := s.Store.PerformanceOverTime(r.Context(), m.ID, int(max(1, min(120, requests/300))))
	if err != nil {
		return p, err
	}
	steps, err := s.Store.CutoverSteps(r.Context(), m.ID)
	if err != nil {
		return p, err
	}
	return newPerformance(m, measured, points, steps), nil
}

func (s *Server) getPerformance(w http.ResponseWriter, r *http.Request, c *call) error {
	m, err := s.Store.Migration(r.Context(), c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	p, err := s.performance(r, m)
	if err != nil {
		return err
	}
	return reply(w, 200, p)
}

// Headline sums the report up in a sentence, and says which way it points.
func (p Performance) Headline() (text, detail, tone string) {
	b, a := p.Before, p.After
	typical, slow := perf.Compare(b.P50, a.P50), perf.Compare(b.P95, a.P95)
	soFar := ""
	if p.Stage == perf.During {
		soFar = "So far: "
	}
	detail = "95% of requests are answered within " + took(a.P95) + ". On the old service it was " + took(b.P95) + "."
	if slow == perf.Unknown {
		detail = "Half of the requests are answered within " + took(a.P50) + ". On the old service it was " + took(b.P50) + "."
	}
	half, _ := changeText(b.P50, a.P50)
	most, _ := changeText(b.P95, a.P95)
	switch {
	case typical == perf.Unknown && b.Requests == 0 && a.Requests == 0:
		return "nothing measured yet", "Ferry measures from the first request that passes through a proxy.", "idle"
	case typical == perf.Unknown && a.Requests == 0:
		return "the old service is being measured", "The comparison starts when the first users are on the new service.", "idle"
	case typical == perf.Unknown:
		return "not enough requests to compare yet", "The comparison needs at least 20 requests on each service.", "idle"
	case slow == perf.Unknown:
		slow, most = typical, half
	case typical != slow && slow == perf.Same:
		return soFar + "typical requests are " + half + ", slow ones take as long as before", detail, toneOf(typical)
	case typical == perf.Faster && slow == perf.Slower:
		return soFar + "typical requests are " + half + ", but slow ones got " + most, detail, "warn"
	case typical == perf.Slower && slow != perf.Slower:
		return soFar + "typical requests are " + half + ", but slow ones got " + most, detail, "warn"
	}
	if slow == perf.Same {
		return soFar + "the new service is about as fast as the old one", detail, "same"
	}
	return soFar + "the new service is " + most, detail, toneOf(slow)
}

func toneOf(c perf.Change) string {
	switch c {
	case perf.Faster:
		return "good"
	case perf.Slower:
		return "warn"
	case perf.Same:
		return "same"
	}
	return "idle"
}

func took(d time.Duration) string {
	switch {
	case d == 0:
		return "No data"
	case d >= time.Second:
		return fmt.Sprintf("%.2f s", d.Seconds())
	case d >= 100*time.Millisecond:
		return fmt.Sprintf("%.0f ms", float64(d)/float64(time.Millisecond))
	case d >= 10*time.Millisecond:
		return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
	}
	return fmt.Sprintf("%.2f ms", float64(d)/float64(time.Millisecond))
}

func upper(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// figure is one line of the report.
type figure struct {
	Name, Help      string
	Before, After   string
	BeforeW, AfterW float64 // bars, in percent
	Change, Tone    string
}

func timeFigure(name, help string, b, a time.Duration) figure {
	f := figure{Name: name, Help: help, Before: took(b), After: took(a)}
	if top := float64(max(b, a)); top > 0 {
		f.BeforeW, f.AfterW = math.Round(1000*float64(b)/top)/10, math.Round(1000*float64(a)/top)/10
	}
	f.Change, f.Tone = changeText(b, a)
	return f
}

func changeText(b, a time.Duration) (text, tone string) {
	switch perf.Compare(b, a) {
	case perf.Faster:
		return fmt.Sprintf("%.0f%% faster", 100*(1-float64(a)/float64(b))), "good"
	case perf.Slower:
		return fmt.Sprintf("%.0f%% slower", 100*(float64(a)/float64(b)-1)), "warn"
	case perf.Same:
		return "About the same", "same"
	}
	return "Not known", "idle"
}

func (p Performance) figures() []figure {
	b, a := p.Before, p.After
	fs := []figure{
		timeFigure("Typical request", "Half are faster", b.P50, a.P50),
		timeFigure("95% of requests", "Are faster than this", b.P95, a.P95),
		timeFigure("99% of requests", "Are faster than this", b.P99, a.P99),
		timeFigure("Average", "", b.Mean, a.Mean),
		timeFigure("Slowest request", "A single one, so it varies", b.Max, a.Max),
	}
	fs[4].Change, fs[4].Tone = "", "idle" // one request proves nothing
	pct := func(f perf.Figures) string {
		if f.Requests == 0 {
			return "No data"
		}
		return fmt.Sprintf("%.2f%%", f.ErrorRatio*100)
	}
	return append(fs, figure{Name: "Failed", Help: "Answers with a server error, or none", Before: pct(b), After: pct(a), Tone: "idle"})
}

func perSecond(f perf.Figures) string {
	switch {
	case f.PerSecond == 0:
		return "Not known"
	case f.PerSecond < 10:
		return fmt.Sprintf("%.1f per second", f.PerSecond)
	}
	return num(int64(math.Round(f.PerSecond))) + " per second"
}

// Markdown writes the report for a ticket, a pull request or a terminal.
func (p Performance) Markdown() string {
	var b strings.Builder
	title, detail, _ := p.Headline()
	fmt.Fprintf(&b, "# Performance of %s\n\n**%s.** %s\n\n", p.Name, upper(title), detail)
	fmt.Fprintf(&b, "| | Old service, before | New service, %s | Change |\n|---|---|---|---|\n", map[perf.Stage]string{perf.During: "so far", perf.After: "after", "": "after"}[p.Stage])
	for _, f := range p.figures() {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", f.Name, f.Before, f.After, f.Change)
	}
	fmt.Fprintf(&b, "| Requests | %s | %s | |\n| Traffic | %s | %s | |\n", num(p.Before.Requests), num(p.After.Requests), perSecond(p.Before), perSecond(p.After))
	if len(p.Routes) > 0 {
		b.WriteString("\n## Routes\n\n95% of the requests are faster than this.\n\n| Route | Before | After | Change |\n|---|---|---|---|\n")
		for _, r := range p.Routes {
			change, _ := changeText(r.Before.P95, r.After.P95)
			name := "Other requests"
			if r.Route != "" {
				name = "`" + r.Route + "`"
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", name, took(r.Before.P95), took(r.After.P95), change)
		}
	}
	if p.SwitchMS > 0 {
		fmt.Fprintf(&b, "\nThe database switch took %s ms. New requests waited during that time.\n", num(p.SwitchMS))
	}
	if len(p.Notes) > 0 {
		b.WriteString("\n## Good to know\n\n")
		for _, n := range p.Notes {
			b.WriteString("- " + n + "\n")
		}
	}
	b.WriteString("\n" + method + "\n")
	return b.String()
}

const method = "Measured at Ferry's proxies, from sending a request on to the last byte of the answer. Times are exact to 5%, and a difference below 10% counts as the same. 50% faster means half the time."

/* The page */

type tick struct {
	At   float64 // percent
	Text string
}

type band struct {
	X, Width float64
	Name     string
}

type hit struct {
	X, Width float64
	Title    string
}

type performanceView struct {
	Migration           migration.Migration
	Weight              int
	P                   Performance
	Title, Detail, Tone string
	Figures             []figure
	Rates               [2]string
	Routes              []routeFigure
	Method              string
	Spread              bool // the chart of how the times are spread
	OldArea, NewArea    string
	Times               []tick
	Over                bool // the chart over time
	OldLine, NewLine    string
	Bands               []band
	Hits                []hit
	Levels              []tick
	Start, End          time.Time
	NewName             string
}

type routeFigure struct {
	Method, Path string
	figure
	BeforeN, AfterN int64
}

func newPerformanceView(m migration.Migration, p Performance) performanceView {
	v := performanceView{Migration: m, Weight: m.Weight(), P: p, Figures: p.figures(), Rates: [2]string{perSecond(p.Before), perSecond(p.After)}, Method: method, NewName: "New service, after"}
	if p.Stage == perf.During {
		v.NewName = "New service, so far"
	}
	v.Title, v.Detail, v.Tone = p.Headline()
	v.Title = upper(v.Title)
	var top time.Duration
	for _, r := range p.Routes {
		top = max(top, r.Before.P95, r.After.P95)
	}
	for _, r := range p.Routes {
		f := routeFigure{figure: timeFigure("", "", r.Before.P95, r.After.P95), BeforeN: r.Before.Requests, AfterN: r.After.Requests}
		if top > 0 { // all routes on one scale
			f.BeforeW, f.AfterW = 100*float64(r.Before.P95)/float64(top), 100*float64(r.After.P95)/float64(top)
		}
		f.Method, f.Path, _ = strings.Cut(r.Route, " ")
		v.Routes = append(v.Routes, f)
	}
	v.spread(p.before, p.after)
	v.timeline(p.Timeline)
	return v
}

// spread draws which share of the requests took how long, on a logarithmic scale.
func (v *performanceView) spread(old, fresh perf.Results) {
	if old.Requests < 100 && fresh.Requests < 100 {
		return
	}
	v.Spread = true
	from, to := math.MaxInt, 0
	for _, r := range []perf.Results{old, fresh} {
		var seen int64
		for i, n := range r.Hist {
			before := seen
			seen += n
			if float64(seen) > .002*float64(r.Requests) {
				from = min(from, i)
			}
			if float64(before) < .995*float64(r.Requests) && n > 0 {
				to = max(to, i)
			}
		}
	}
	from, to = max(0, from-3), to+4
	at := func(r perf.Results, i int) float64 { // smoothed, because the buckets are fine
		sum, weight := 0.0, 0.0
		for d, w := range map[int]float64{-1: 1, 0: 2, 1: 1} {
			if j := i + d; j >= 0 && j < len(r.Hist) {
				sum += w * float64(r.Hist[j])
			}
			weight += w
		}
		if r.Requests == 0 {
			return 0
		}
		return sum / weight / float64(r.Requests)
	}
	top := 0.0
	for i := from; i <= to; i++ {
		top = max(top, at(old, i), at(fresh, i))
	}
	x := func(i int) float64 { return 1000 * float64(i-from) / float64(to-from) }
	area := func(r perf.Results) string {
		if r.Requests == 0 {
			return ""
		}
		var b strings.Builder
		b.WriteString("M0 100")
		for i := from; i <= to; i++ {
			fmt.Fprintf(&b, "L%.1f %.1f", x(i), 100-92*at(r, i)/top)
		}
		b.WriteString("L1000 100")
		return b.String()
	}
	v.OldArea, v.NewArea = area(old), area(fresh)
	low, high := float64(perf.Upper(from)), float64(perf.Upper(to))
	last := math.Inf(-1)
	for e := time.Microsecond; e <= 100*time.Second; e *= 10 {
		for _, n := range []time.Duration{1, 2, 5} {
			pos := 100 * math.Log(float64(n*e)/low) / math.Log(high/low)
			if pos >= 3 && pos <= 96 && pos-last >= 9 {
				v.Times, last = append(v.Times, tick{math.Round(pos*100) / 100, round(n * e)}), pos
			}
		}
	}
}

// round writes round times.
func round(d time.Duration) string {
	if d >= time.Second {
		return fmt.Sprintf("%g s", d.Seconds())
	}
	return fmt.Sprintf("%g ms", float64(d)/float64(time.Millisecond))
}

func niceTop(d time.Duration) time.Duration {
	for e := 10 * time.Microsecond; ; e *= 10 {
		for _, n := range []time.Duration{1, 2, 4, 5, 10} {
			if n*e >= d {
				return n * e
			}
		}
	}
}

var stageNames = map[perf.Stage]string{perf.Before: "Before", perf.During: "Moving", perf.After: "After"}

// timeline draws the time for 95% of the requests over the whole migration.
func (v *performanceView) timeline(ps []TimelinePoint) {
	var top time.Duration
	known := 0
	for _, p := range ps {
		top = max(top, p.Old.P95, p.New.P95)
		if p.Old.P95+p.New.P95 > 0 {
			known++
		}
	}
	if known < 2 {
		return
	}
	v.Over, v.Start, v.End = true, ps[0].At, ps[len(ps)-1].At
	top = niceTop(top * 6 / 5) // room for the names
	x := func(t time.Time) float64 {
		return math.Round(1e4*float64(t.Sub(v.Start))/float64(max(1, v.End.Sub(v.Start)))) / 100
	}
	v.Levels = []tick{{0, round(top)}, {50, round(top / 2)}}
	var lines [2]strings.Builder
	var stage perf.Stage
	for i, p := range ps {
		for j, f := range []perf.Figures{p.Old, p.New} {
			if f.P95 > 0 {
				c := byte('L')
				if lines[j].Len() == 0 {
					c = 'M'
				}
				fmt.Fprintf(&lines[j], "%c%g %.1f", c, x(p.At)*10, 100-100*float64(f.P95)/float64(top))
			}
		}
		if p.Stage != stage {
			stage = p.Stage
			v.Bands = append(v.Bands, band{X: x(p.At), Name: stageNames[p.Stage]})
		}
		end := 100.0
		if i+1 < len(ps) {
			end = x(ps[i+1].At)
		}
		text := p.At.UTC().Format("Jan 2, 15:04:05 UTC") + ": 95% faster than"
		var parts []string
		if p.Old.P95 > 0 {
			parts = append(parts, " "+took(p.Old.P95)+" on the old service")
		}
		if p.New.P95 > 0 {
			parts = append(parts, " "+took(p.New.P95)+" on the new service")
		}
		if parts != nil {
			v.Hits = append(v.Hits, hit{x(p.At), max(0, end-x(p.At)), text + strings.Join(parts, ",")})
		}
	}
	for i := range v.Bands {
		end := 100.0
		if i+1 < len(v.Bands) {
			end = v.Bands[i+1].X
		}
		v.Bands[i].Width = end - v.Bands[i].X
	}
	// A narrow band has no room for its name.
	for i := range v.Bands {
		if v.Bands[i].Width < 8 {
			v.Bands[i].Name = ""
		}
	}
	v.OldLine, v.NewLine = lines[0].String(), lines[1].String()
}

func (s *Server) pagePerformance(w http.ResponseWriter, r *http.Request, c *call) error {
	m, err := s.Store.Migration(r.Context(), c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	p, err := s.performance(r, m)
	if err != nil {
		return err
	}
	if r.URL.Query().Get("format") == "md" {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+cmp.Or(m.Name, "migration")+`-performance.md"`)
		_, err := w.Write([]byte(p.Markdown())) //nolint:gosec // a download, and not HTML
		return err
	}
	return s.renderMigration(w, r, c, 200, "performance", m, "Performance", newPerformanceView(m, p))
}
