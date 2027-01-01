package httpapi

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"ferry/internal/auth"
	"ferry/internal/codeview"
	"ferry/internal/migration"
	"ferry/internal/ops"
	"ferry/internal/store"
)

//go:embed web
var webFiles embed.FS

// assetVersion changes with the files, so a browser never mixes an old
// stylesheet with a new page.
var assetVersion = func() string {
	h := sha256.New()
	names, err := fs.Glob(webFiles, "web/assets/*")
	if err != nil {
		panic(err)
	}
	for _, n := range names {
		b, err := webFiles.ReadFile(n)
		if err != nil {
			panic(err)
		}
		_, _ = h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

var phaseNames = map[migration.Phase]string{
	migration.Draft: "Draft", migration.ShadowPhase: "Comparing", migration.CanaryPhase: "Shifting traffic",
	migration.Replicating: "Copying data", migration.Verifying: "Checking data", migration.Ready: "Ready to switch",
	migration.Cutover: "Switching database", migration.Observing: "Observing", migration.RollingBack: "Rolling back",
	migration.Finalised: "Finished", migration.RolledBack: "Rolled back",
}

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"phase":   func(p migration.Phase) string { return phaseNames[p] },
	"tone":    tone,
	"asset":   func(name string) string { return "/assets/" + name + "?v=" + assetVersion },
	"num":     num,
	"list":    func(v ...string) []string { return v },
	"words":   strings.Fields,
	"group":   group,
	"flow":    newFlow,
	"host":    host,
	"initial": func(s string) string { return strings.ToUpper(s[:min(1, len(s))]) },
	"iso":     func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"blocked": func(next string) bool { return strings.HasPrefix(next, "blocked") },
	"pct":     func(f float64) string { return fmt.Sprintf("%.2f%%", f*100) },
	"failed": func(s migration.Side) string {
		if s.Requests == 0 {
			return "No data"
		}
		return fmt.Sprintf("%.2f%%", s.ErrorRatio()*100)
	},
	"when":   func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") },
	"span":   span,
	"state":  state,
	"now":    func(tab, name string) bool { return tab == name },
	"micros": micros,
	"numbered": func(p codeview.Part) (out []codeLine) {
		for i, t := range p.Highlight() {
			out = append(out, codeLine{p.From + i, t})
		}
		return out
	},
	"clock": func(t time.Time) string { return t.UTC().Format("15:04:05") },
	"about": about,
	"lower": func(s string) string { return strings.ToLower(strings.TrimPrefix(s, "About ")) },
	"join":  strings.Join,
	"part":  func(f float64) int { return int(100 * f) },
	"share": func(f float64) string { return fmt.Sprintf("%.0f%%", f*100) },
	"ms": func(d time.Duration) string {
		if d == 0 {
			return "No data"
		}
		if d >= time.Second {
			return fmt.Sprintf("%.1f s", d.Seconds())
		}
		return fmt.Sprintf("%.3g ms", float64(d)/float64(time.Millisecond))
	},
	"bytes": func(n int64) string {
		switch {
		case n >= 1<<20:
			return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
		case n >= 1<<10:
			return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
		}
		return fmt.Sprintf("%d bytes", n)
	},
}).ParseFS(webFiles, "web/templates/*.html"))

// tone chooses the color of a migration's state, which always has a word too.
func tone(m migration.Migration) string {
	switch {
	case m.Phase == migration.RollingBack || m.Phase == migration.RolledBack:
		return "error"
	case m.Paused || m.Phase == migration.Ready:
		return "warn" // it waits for a person
	case m.Phase == migration.Observing || m.Phase == migration.Finalised:
		return "good"
	case m.Phase == migration.Draft:
		return "idle"
	}
	return "active"
}

// state chooses the icon of a migration's state.
func state(m migration.Migration) string {
	switch {
	case m.Paused:
		return "pause"
	case m.Phase == migration.RollingBack || m.Phase == migration.RolledBack:
		return "back"
	case m.Phase == migration.Finalised || m.Phase == migration.Observing:
		return "check"
	case m.Phase == migration.Ready:
		return "clock"
	case m.Phase == migration.Draft:
		return "draft"
	}
	return "flow"
}

// group sorts migrations for the filter on the project page.
func group(m migration.Migration) string {
	switch {
	case m.Phase.Terminal():
		return "done"
	case m.Paused || m.Phase == migration.Draft || m.Phase == migration.Ready:
		return "waiting"
	}
	return "moving"
}

// span writes a length of time as people say it: "minute", "15 seconds".
func span(d time.Duration) string {
	n, unit := int64(d/time.Second), "second"
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		n, unit = int64(d/time.Hour), "hour"
	case d >= time.Minute && d%time.Minute == 0:
		n, unit = int64(d/time.Minute), "minute"
	}
	if n == 1 {
		return unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func host(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// flow is the picture of requests passing through Ferry. Its coordinates are
// used by app.js too: 1000 wide, 220 high, with Ferry at 420.
type flow struct {
	Mode             string // split, compare or hold
	Weight, Old      int    // percent
	Rate             int    // requests per second from users
	OldBody, OldEdge string // the outlines of the two branches
	NewBody, NewEdge string
}

func newFlow(mode string, weight, rate int) flow {
	const top, bottom = 80.0, 140.0 // of the trunk
	split := bottom - (bottom-top)*float64(weight)/100
	f := flow{Mode: mode, Weight: weight, Old: 100 - weight, Rate: rate}
	f.OldBody, f.OldEdge = branch(top, split, 55)
	f.NewBody, f.NewEdge = branch(split, bottom, 165)
	return f
}

// branch draws a band that leaves Ferry between two heights and ends around another.
func branch(from, to, end float64) (body, edge string) {
	a, b := end-(to-from)/2, end+(to-from)/2
	upper := fmt.Sprintf("M420 %gC600 %g 620 %g 800 %gH1000", from, from, a, a)
	return upper + fmt.Sprintf("V%gH800C620 %g 600 %g 420 %gz", b, b, to, to),
		upper + fmt.Sprintf("M420 %gC600 %g 620 %g 800 %gH1000", to, to, b, b)
}

// num writes 184220 as 184,220.
func num(n any) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func assets() http.Handler {
	sub, err := fs.Sub(webFiles, "web/assets")
	if err != nil {
		panic(err)
	}
	h := http.StripPrefix("/assets/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=300")
		h.ServeHTTP(w, r)
	})
}

type crumb struct{ Name, URL string }

type view struct {
	Title, Who string
	Crumbs     []crumb
	Data       any
	Side       *sidebar
	Shell      *shell // on the pages of a migration
}

// shell is what all pages of a migration share: tabs, state and actions.
type shell struct {
	Migration migration.Migration
	Tab       string
	Actions   []actionView
	Approval  *approval // while a database switch waits for a second person
}

// approval says who has to act on a requested database switch.
type approval struct {
	By         string // who requested it
	Mine       bool   // the reader requested it
	Allowed    bool   // the reader can approve it
	Known      bool   // the reader may see who can approve it
	CanInvite  bool   // the reader can add people
	People     []string
	OtherCount int // approvers left out of People
}

const approversShown = 3

// approvalOf returns nil when no switch waits for approval. A paused migration
// can't be approved, so it has to be resumed first.
func (s *Server) approvalOf(r *http.Request, c *call, m migration.Migration) (*approval, error) {
	if m.Phase != migration.Ready || m.RequestedBy == "" || m.Paused {
		return nil, nil
	}
	a := &approval{By: m.RequestedBy, Mine: m.RequestedBy == c.who.Person, Known: c.role.Can(auth.Operate), CanInvite: c.role.Can(auth.Manage)}
	a.Allowed = !a.Mine && c.role.Can(auth.Approve)
	if a.Allowed || !a.Known {
		return a, nil
	}
	ms, err := s.Store.Members(r.Context(), c.project)
	if err != nil {
		return nil, err
	}
	for _, p := range ms {
		if p.Email != m.RequestedBy && p.Role.Can(auth.Approve) {
			a.People = append(a.People, p.Email)
		}
	}
	if n := len(a.People); n > approversShown {
		a.People, a.OtherCount = a.People[:approversShown], n-approversShown
	}
	return a, nil
}

// Tab is a page of a migration.
type tabView struct{ Name, URL, Icon string }

// Tabs lists the pages.
func (s shell) Tabs() []tabView {
	base := "/p/" + s.Migration.ProjectID + "/m/" + s.Migration.ID
	return []tabView{{"Overview", base, "flow"}, {"Differences", base + "/differences", "diff"}, {"Performance", base + "/performance", "chart"},
		{"Decisions", base + "/decisions", "shield"}, {"Requests", base + "/requests", "search"}, {"Code", base + "/code", "code"}}
}

func (s *Server) renderMigration(w http.ResponseWriter, r *http.Request, c *call, status int, name string, m migration.Migration, tab string, data any) error {
	b, err := s.sidebar(r, c, m.ID)
	if err != nil {
		return err
	}
	sh := &shell{Migration: m, Tab: tab}
	if sh.Approval, err = s.approvalOf(r, c, m); err != nil {
		return err
	}
	for _, a := range ops.Order {
		if perm, _ := ops.Permission(a); c.role.Can(perm) && ops.Blocked(a, m, c.who.Person, time.Now()) == "" {
			av := actionText[a]
			av.Name = a
			sh.Actions = append(sh.Actions, av)
		}
	}
	title := m.Name
	if tab != "Overview" {
		title = tab + " of " + m.Name
	}
	s.render(w, status, name, view{title, c.who.Person, []crumb{{"Projects", "/"}, {b.Project.Name, "/p/" + c.project}}, data, b, sh})
	return nil
}

func (s *Server) render(w http.ResponseWriter, status int, name string, v view) {
	var b bytes.Buffer
	if err := templates.ExecuteTemplate(&b, name, v); err != nil {
		s.Log.Error("template failed", "template", name, "err", err)
		http.Error(w, "Something went wrong on our side", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

func (s *Server) pageLogin(w http.ResponseWriter, _ *http.Request) {
	s.render(w, 200, "login", view{Title: "Sign in", Data: s.OIDC != nil})
}

func (s *Server) pageProjects(w http.ResponseWriter, r *http.Request, c *call) error {
	ps, err := s.Store.ProjectsFor(r.Context(), c.who)
	if err != nil {
		return err
	}
	v := homeView{Projects: ps}
	names := map[string]string{}
	var ids []string
	for _, p := range ps {
		names[p.ID], ids = p.Name, append(ids, p.ID)
	}
	ms, err := s.Store.RecentMigrations(r.Context(), ids, 25)
	if err != nil {
		return err
	}
	for _, m := range ms {
		v.Migrations = append(v.Migrations, rowView{m, names[m.ProjectID]})
	}
	as, err := s.Store.Activity(r.Context(), ids, 0, 12)
	if err != nil {
		return err
	}
	v.Activity = activityViews(as)
	s.render(w, 200, "projects", view{Title: "Projects", Who: c.who.Person, Data: v, Side: &sidebar{Projects: ps, Here: "Migrations"}})
	return nil
}

type homeView struct {
	Projects   []store.Project
	Migrations []rowView
	Activity   []activityView
}

// rowView is a migration in a list. Project is only set in a list of several.
type rowView struct {
	migration.Migration
	Project string
}

// Track says which steps are done, for the small picture in a list. It is
// empty for a migration that went back.
func (r rowView) Track() (track []phaseView) {
	path := phasePath(r.Migration)
	at := slices.Index(path, r.Phase)
	if path[0] != migration.Draft {
		return nil
	}
	for i, ph := range path {
		track = append(track, phaseView{Phase: ph, Now: i == at && !r.Phase.Terminal(), Done: i < at || r.Phase.Terminal()})
	}
	return track
}

// At is the number of the current step.
func (r rowView) At() int { return slices.Index(phasePath(r.Migration), r.Phase) + 1 }

type projectView struct {
	Project    store.Project
	Migrations []rowView
	Counts     map[string]int
	CanCreate  bool
	Errors     []string
	Name, Spec string
	Methods    []string
	Activity   []activityView
	Role       auth.Role
	People     int
}

const exampleSpec = `{
  "legacy": { "url": "http://orders-old:3000" },
  "candidate": { "url": "http://orders-new:8080" },
  "routes": [
    { "method": "GET", "path": "/orders/{id}", "read_only": true }
  ]
}`

func (s *Server) showProject(w http.ResponseWriter, r *http.Request, c *call, status int, pv projectView) error {
	var err error
	if pv.Project, err = s.Store.Project(r.Context(), c.project); err != nil {
		return err
	}
	ms, err := s.Store.Migrations(r.Context(), c.project)
	if err != nil {
		return err
	}
	pv.Counts = map[string]int{"all": len(ms)}
	for _, m := range ms {
		pv.Migrations = append(pv.Migrations, rowView{Migration: m})
		pv.Counts[group(m)]++
	}
	pv.Methods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	pv.CanCreate, pv.Role = c.role.Can(auth.Operate), c.role
	as, err := s.Store.Activity(r.Context(), []string{c.project}, 0, 10)
	if err != nil {
		return err
	}
	pv.Activity = activityViews(as)
	people, err := s.Store.Members(r.Context(), c.project)
	if err != nil {
		return err
	}
	pv.People = len(people)
	return s.renderProject(w, r, c, status, "project", "Migrations", pv)
}

func (s *Server) pageProject(w http.ResponseWriter, r *http.Request, c *call) error {
	return s.showProject(w, r, c, 200, projectView{Spec: exampleSpec})
}

func (s *Server) formCreate(w http.ResponseWriter, r *http.Request, c *call) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		return badRequest("the form could not be read")
	}
	in := migrationInput{Name: r.PostFormValue("name")}
	raw := r.PostFormValue("spec")
	err := decodeStrict(json.NewDecoder(strings.NewReader(raw)), &in.Spec)
	var m migration.Migration
	if err == nil {
		m, err = s.create(r, c, in)
	}
	if err != nil {
		pv := projectView{Name: in.Name, Spec: raw}
		var ae *apiError
		for _, f := range migration.FieldErrors(err) {
			pv.Errors = append(pv.Errors, f.Error())
		}
		if errors.As(err, &ae) {
			pv.Errors = append(pv.Errors, ae.Title+": "+ae.Detail)
		} else if errors.Is(err, store.ErrExists) {
			pv.Errors = append(pv.Errors, "That name is already used")
		}
		if pv.Errors == nil {
			return err
		}
		return s.showProject(w, r, c, 422, pv)
	}
	http.Redirect(w, r, "/p/"+c.project+"/m/"+m.ID, http.StatusSeeOther)
	return nil
}

type actionView struct {
	Name        ops.Action
	Label, Help string
	Main        bool // the next step
	Danger      bool
	Icon        string
	Done        string // said once it has happened
}

var actionText = map[ops.Action]actionView{
	ops.Start:          {Label: "Start comparing", Icon: "play", Done: "Comparing has started", Help: "Copies safe reads to the new service and compares the answers. Users keep getting answers from the old service.", Main: true},
	ops.Pause:          {Label: "Pause", Icon: "pause", Done: "Migration paused", Help: "Stops the migration from moving forward. Automatic rollback stays on."},
	ops.Resume:         {Label: "Resume", Icon: "play", Done: "Migration resumed", Help: "Lets the migration move forward again.", Main: true},
	ops.Restart:        {Label: "Restart this step", Icon: "restart", Done: "Step restarted", Help: "Clears the results of this step, for example after you deploy a fix."},
	ops.RequestCutover: {Label: "Request the database switch", Icon: "swap", Done: "Database switch requested", Help: "Someone else with the approver or admin role must approve it.", Main: true},
	ops.ApproveCutover: {Label: "Approve the database switch", Icon: "swap", Done: "Database switch approved", Help: "Holds requests for a moment, moves to the new database, then lets them through.", Main: true},
	ops.Finalise:       {Label: "Finish the migration", Icon: "flag", Done: "Migration finished", Help: "Stops copying data back to the old database. After this, Ferry can't roll back.", Danger: true},
	ops.Rollback:       {Label: "Roll back", Icon: "back", Done: "Rollback started", Help: "Sends all traffic to the old service. If the database has moved, new data is kept and requests are held for a moment.", Danger: true},
}

var phaseHelp = map[migration.Phase]string{
	migration.Draft:       "Nothing has changed for your users yet. Everything goes to the old service until someone starts the move.",
	migration.ShadowPhase: "Users get every answer from the old service. Ferry also sends copies of safe reads to the new one and compares the answers.",
	migration.CanaryPhase: "A growing share of users moves to the new service. If it fails more often or gets slower, Ferry sends everyone back.",
	migration.Replicating: "The new service answers all requests, still on the old database. Ferry copies the rows to the new database and keeps them up to date.",
	migration.Verifying:   "Ferry compares every row in the old and the new database.",
	migration.Ready:       "The databases match. One person requests the switch and another approves it.",
	migration.Cutover:     "Requests wait at Ferry for a moment while the new database takes over. None are dropped.",
	migration.Observing:   "Everything runs on the new service and database. Changes are copied back to the old one, so rolling back is still possible.",
	migration.Finalised:   "The move is complete. The old database no longer gets the changes.",
	migration.RollingBack: "Requests wait for a moment while the old database takes over again. New data is kept.",
	migration.RolledBack:  "All traffic is on the old service again. To try once more, create a new migration.",
}

type phaseView struct {
	Phase     migration.Phase
	Now, Done bool
	Help      string
	Took      string // how long a finished one lasted
	Shares    []shareView
}

// shareView is one step of the traffic shift.
type shareView struct {
	Percent   int
	Now, Done bool
}

// guard is the evidence against the new service, for people.
type guard struct {
	State   string // off, on, or tripped
	Percent int    // of what it takes to go back
	Meter   int    // the same, at most 100
	Run     migration.Count
	Normal  migration.Count // on the old service
	Matters string          // the smallest rise that matters
	Tone    string
}

func newGuard(st Status) guard {
	m, o := st.Migration, st.Observation
	g := guard{State: "off", Tone: "idle", Normal: m.Baseline.Plus(o.StepLegacy), Matters: plain(math.Round(m.Spec.Health.MaxErrorRatio*1e8)/1e6) + "%"}
	switch {
	case m.Phase == migration.RolledBack || m.Phase == migration.RollingBack:
		g.State, g.Tone = "tripped", "error"
		return g
	case m.Weight() == 0 || m.Phase.Terminal():
		return g
	}
	e := m.Evidence(o)
	g.State, g.Run, g.Tone = "on", e.Worst().Run, "good"
	g.Percent = int(math.Round(100 * e.Worst().Score / migration.EvidenceLimit))
	g.Meter = min(100, g.Percent)
	if e.Strong() || o.BreakerOpen {
		g.Tone = "error"
	} else if e.Suspicious() {
		g.Tone = "warn"
	}
	return g
}

type eventView struct {
	At          time.Time
	Actor, What string
}

type migrationView struct {
	S               Status
	Flow            flow
	Traffic         string // for the chart, as JSON
	Phases          []phaseView
	Events, Earlier []eventView
	Guard           guard
	Speed           speedView
}

func flowOf(st Status) flow {
	mode, o := "split", st.Observation
	users := o.Legacy.Requests + o.Candidate.Requests
	switch st.Migration.Phase {
	case migration.ShadowPhase:
		mode, users = "compare", o.Legacy.Requests // the others are copies
	case migration.Cutover, migration.RollingBack:
		mode = "hold"
	}
	return newFlow(mode, st.Weight, int(math.Ceil(float64(users)/st.Migration.Spec.Health.Window.D().Seconds())))
}

const (
	chartStep   = 5 * time.Second
	chartPoints = 60
)

// traffic lists [time, then old and new: requests per second, failed percent, milliseconds].
func (s *Server) traffic(r *http.Request, id string) (string, error) {
	ps, err := s.Store.Traffic(r.Context(), id, chartStep, chartPoints)
	if err != nil {
		return "", err
	}
	side := func(s migration.Side) (rate float64, failed, took *float64) {
		rate = float64(s.Requests) / chartStep.Seconds()
		if s.Requests > 0 {
			f, t := s.ErrorRatio()*100, float64(s.P95)/float64(time.Millisecond)
			failed, took = &f, &t
		}
		return rate, failed, took
	}
	out := make([][7]any, 0, len(ps))
	for _, p := range ps {
		or, of, ot := side(p.Legacy)
		nr, nf, nt := side(p.Candidate)
		out = append(out, [7]any{p.At.Unix(), or, nr, of, nf, ot, nt})
	}
	b, err := json.Marshal(out)
	return string(b), err
}

func (s *Server) pageMigration(w http.ResponseWriter, r *http.Request, c *call) error {
	st, err := s.status(r, c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	m := st.Migration
	v := migrationView{S: st, Flow: flowOf(st), Guard: newGuard(st)}
	if v.Speed, err = s.speed(r, m); err != nil {
		return err
	}
	if v.Traffic, err = s.traffic(r, m.ID); err != nil {
		return err
	}
	ev, err := s.Store.Events(r.Context(), c.project, m.ID, 0, 100)
	if err != nil {
		return err
	}
	lasted := phaseTimes(ev)
	done := true
	for _, ph := range phasePath(m) {
		now := ph == m.Phase
		done = done && !now
		pv := phaseView{Phase: ph, Now: now, Done: done, Help: phaseHelp[ph]}
		if d := lasted[ph]; done && d > 0 {
			pv.Took = brief(d)
		}
		if ph == migration.CanaryPhase {
			for i, n := range m.Spec.Canary.Steps {
				pv.Shares = append(pv.Shares, shareView{n, now && i == m.Step, done || (now && i < m.Step)})
			}
		}
		v.Phases = append(v.Phases, pv)
	}
	for _, e := range ev[:min(len(ev), 30)] {
		what, _, _ := describe(e)
		v.Events = append(v.Events, eventView{e.At, e.Actor, what})
	}
	if len(v.Events) > 8 {
		v.Events, v.Earlier = v.Events[:8], v.Events[8:]
	}
	return s.renderMigration(w, r, c, 200, "migration", m, "Overview", v)
}

// phasePath lists the phases a migration goes through.
func phasePath(m migration.Migration) []migration.Phase {
	if m.Phase == migration.RollingBack || m.Phase == migration.RolledBack {
		return []migration.Phase{migration.RollingBack, migration.RolledBack}
	}
	path := []migration.Phase{migration.Draft, migration.ShadowPhase, migration.CanaryPhase}
	if m.Spec.Data != nil {
		path = append(path, migration.Replicating, migration.Verifying, migration.Ready, migration.Cutover)
	}
	return append(path, migration.Observing, migration.Finalised)
}

// phaseTimes adds up how long each phase lasted. Events are newest first.
func phaseTimes(ev []store.Event) map[migration.Phase]time.Duration {
	out := map[migration.Phase]time.Duration{}
	var since time.Time
	for i := len(ev) - 1; i >= 0; i-- {
		var d struct{ From, To migration.Phase }
		_ = json.Unmarshal(ev[i].Detail, &d)
		if d.To == "" || d.To == d.From {
			continue
		}
		if !since.IsZero() {
			out[d.From] += ev[i].At.Sub(since)
		}
		since = ev[i].At
	}
	return out
}

// about writes a time that is only an estimate.
func about(d migration.Duration) string {
	m := int(math.Ceil(d.D().Minutes()))
	switch {
	case d.D() < time.Minute:
		return "Under a minute"
	case m < 120:
		return fmt.Sprintf("About %d min", m)
	case m < 48*60:
		return fmt.Sprintf("About %d hours", int(math.Round(float64(m)/60)))
	}
	return fmt.Sprintf("About %d days", int(math.Round(float64(m)/(24*60))))
}

// brief writes a length of time in little space.
func brief(d time.Duration) string {
	switch {
	case d < time.Second:
		return "under 1s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
}

// speedView is the performance report in short.
type speedView struct {
	Title, Detail, Tone string
	Figures             []figure
}

func (s *Server) speed(r *http.Request, m migration.Migration) (v speedView, err error) {
	measured, err := s.Store.Performance(r.Context(), m.ID)
	if err != nil {
		return v, err
	}
	p := newPerformance(m, measured, nil, nil)
	v.Title, v.Detail, v.Tone = p.Headline()
	v.Title = upper(v.Title)
	if p.Before.Requests > 0 || p.After.Requests > 0 {
		v.Figures = p.figures()[:3]
	}
	return v, nil
}

func (s *Server) formAct(w http.ResponseWriter, r *http.Request, c *call) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		return badRequest("the form could not be read")
	}
	version, err := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
	if err != nil || version < 1 {
		return badRequest("the page is out of date")
	}
	action := r.PostFormValue("action")
	if action == string(ops.Rollback) {
		version = 0 // must work even if the state changed a moment ago
	}
	if _, err := s.do(r, c, version, action, r.PostFormValue("reason")); err != nil {
		return err
	}
	//nolint:gosec // always a path on this site: it starts with /p/
	http.Redirect(w, r, "/p/"+c.project+"/m/"+r.PathValue("id"), http.StatusSeeOther)
	return nil
}
