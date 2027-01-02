package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"ferry/internal/auth"
	"ferry/internal/migration"
	"ferry/internal/store"
)

// sidebar is the navigation at the left of every page.
type sidebar struct {
	Projects   []store.Project // on the start page
	Project    store.Project   // everywhere else
	Here       string          // the page, or the ID of a migration
	Manage     bool
	Migrations []migration.Migration
}

// Deep reports whether the page belongs to one migration.
func (b sidebar) Deep() bool {
	return b.Here != "Migrations" && b.Here != "Activity" && b.Here != "People"
}

const inSidebar = 20

func (s *Server) sidebar(r *http.Request, c *call, here string) (*sidebar, error) {
	b := &sidebar{Here: here, Manage: c.role.Can(auth.Manage)}
	var err error
	if b.Project, err = s.Store.Project(r.Context(), c.project); err != nil {
		return nil, err
	}
	b.Migrations, err = s.Store.RecentMigrations(r.Context(), []string{c.project}, inSidebar)
	return b, err
}

// renderProject shows a page of a project that isn't about one migration.
func (s *Server) renderProject(w http.ResponseWriter, r *http.Request, c *call, status int, name, here string, data any) error {
	b, err := s.sidebar(r, c, here)
	if err != nil {
		return err
	}
	v := view{Title: b.Project.Name, Who: c.who.Person, Crumbs: []crumb{{"Projects", "/"}, {b.Project.Name, "/p/" + c.project}}, Data: data, Side: b}
	if here != "Migrations" {
		v.Title = here + " in " + b.Project.Name
	}
	s.render(w, status, name, v)
	return nil
}

// activityView is one thing that happened, in words.
type activityView struct {
	At                time.Time
	Actor, What, Icon string
	Tone              string
	Migration, URL    string
}

// eventText names the changes that don't move a migration to another phase.
var eventText = map[string]string{
	"auto.canary":          "More traffic moved",
	"user.request_cutover": "Database switch requested",
	"switch.hold":          "Database switch started",
	"migration.created":    "Migration created",
	"migration.updated":    "Configuration changed",
	"project.created":      "Project created",
	"token.revoked":        "Token revoked",
	"code.saved":           "Code of both services saved",
}

var eventIcon = map[string]string{
	"migration.created": "plus", "project.created": "project", "member.set": "people", "token.created": "key", "token.revoked": "key",
	"user.pause": "pause", "user.resume": "play", "user.restart_step": "restart", "proxy.forgotten": "trash", "code.saved": "code",
}

// describe puts an audit entry in words.
func describe(e store.Event) (what, icon, color string) {
	var d struct {
		From, To                         migration.Phase
		Reason, Email, Name, Role, Proxy string
	}
	_ = json.Unmarshal(e.Detail, &d)
	if what = eventText[e.Action]; what == "" {
		_, what, _ = strings.Cut(e.Action, ".")
		what = strings.ReplaceAll(what, "_", " ")
	}
	if icon = eventIcon[e.Action]; icon == "" {
		icon = "flow"
	}
	color = "idle"
	switch e.Action {
	case "member.set":
		if what = d.Email + " is now " + d.Role; d.Role == "" {
			what = d.Email + " removed"
		}
	case "token.created":
		what = fmt.Sprintf("Token %s created, with the role %s", d.Name, d.Role)
	case "proxy.forgotten":
		what = "Proxy " + d.Proxy + " forgotten"
	}
	if d.To != "" && d.To != d.From {
		what = phaseNames[d.From] + " to " + phaseNames[d.To]
		m := migration.Migration{Phase: d.To}
		icon, color = state(m), tone(m)
	}
	if d.Reason != "" {
		what += ": " + d.Reason
	}
	return what, icon, color
}

func activityViews(as []store.Activity) (out []activityView) {
	for _, a := range as {
		v := activityView{At: a.At, Actor: a.Actor}
		v.What, v.Icon, v.Tone = describe(a.Event)
		if a.MigrationID != nil && a.Migration != nil {
			v.Migration, v.URL = *a.Migration, "/p/"+a.ProjectID+"/m/"+*a.MigrationID
		}
		out = append(out, v)
	}
	return out
}

type dayView struct {
	Date   string
	Events []activityView
}

type activityPage struct {
	Days  []dayView
	Older int64 // the entry to go on from
	Later bool  // not the newest page
}

const perPage = 50

func (s *Server) pageActivity(w http.ResponseWriter, r *http.Request, c *call) error {
	before, err := beforeParam(r)
	if err != nil {
		return err
	}
	as, err := s.Store.Activity(r.Context(), []string{c.project}, before, perPage+1)
	if err != nil {
		return err
	}
	v := activityPage{Later: before != 0}
	if len(as) > perPage {
		as = as[:perPage]
		v.Older = as[perPage-1].ID
	}
	for _, a := range activityViews(as) {
		day := a.At.UTC().Format("2 January 2006")
		if n := len(v.Days); n == 0 || v.Days[n-1].Date != day {
			v.Days = append(v.Days, dayView{Date: day})
		}
		d := &v.Days[len(v.Days)-1]
		d.Events = append(d.Events, a)
	}
	return s.renderProject(w, r, c, 200, "activity", "Activity", v)
}

func beforeParam(r *http.Request) (before int64, err error) {
	if q := r.URL.Query().Get("before"); q != "" {
		if before, err = strconv.ParseInt(q, 10, 64); err != nil || before < 1 {
			return 0, field("before", "must be a positive number")
		}
	}
	return before, nil
}

type tokenView struct {
	store.Token
	State string // Active, Expired or Revoked
}

type peoplePage struct {
	URL                 string
	Me                  string
	Members             []store.Member
	Tokens              []tokenView
	Roles               []auth.Role
	Secret              string // of a new token, shown once
	Errors, TokenErrors []string
	Email, Name, Days   string
}

func (s *Server) showPeople(w http.ResponseWriter, r *http.Request, c *call, status int, v peoplePage) error {
	v.URL, v.Me = "/p/"+c.project+"/people", c.who.Person
	v.Roles = []auth.Role{auth.Viewer, auth.Operator, auth.Approver, auth.Admin}
	if v.Days == "" {
		v.Days = "30"
	}
	var err error
	if v.Members, err = s.Store.Members(r.Context(), c.project); err != nil {
		return err
	}
	ts, err := s.Store.Tokens(r.Context(), c.project)
	if err != nil {
		return err
	}
	for _, t := range ts {
		tv := tokenView{t, "Active"}
		if t.RevokedAt != nil {
			tv.State = "Revoked"
		} else if t.ExpiresAt.Before(time.Now()) {
			tv.State = "Expired"
		}
		v.Tokens = append(v.Tokens, tv)
	}
	return s.renderProject(w, r, c, status, "people", "People", v)
}

func (s *Server) pagePeople(w http.ResponseWriter, r *http.Request, c *call) error {
	return s.showPeople(w, r, c, 200, peoplePage{})
}

// formPeople changes people and tokens. The form says what to do.
func (s *Server) formPeople(w http.ResponseWriter, r *http.Request, c *call) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		return badRequest("the form could not be read")
	}
	f := r.PostFormValue
	texts := func(err error) (out []string) {
		for _, fe := range migration.FieldErrors(err) {
			out = append(out, "The "+fe.Field+" "+fe.Message)
		}
		if errors.Is(err, store.ErrLastAdmin) {
			out = append(out, "A project needs at least one admin")
		}
		return out
	}
	var err error
	switch f("do") {
	case "set":
		if f("role") == "" { // only the button for it removes someone
			err = field("role", "is missing")
			break
		}
		err = s.saveMember(r, c, store.Member{Email: strings.TrimSpace(f("email")), Role: auth.Role(f("role"))})
	case "remove":
		err = s.saveMember(r, c, store.Member{Email: f("email")})
	case "revoke":
		err = s.Store.RevokeToken(r.Context(), c.project, f("token"), c.who.Label)
	case "token":
		days, _ := strconv.Atoi(f("days")) // zero is refused with a message
		secret, _, err := s.newToken(r, c, tokenInput{Name: f("name"), Role: auth.Role(f("role")), Days: days})
		if t := texts(err); t != nil {
			return s.showPeople(w, r, c, 422, peoplePage{TokenErrors: t, Name: f("name"), Days: f("days")})
		} else if err != nil {
			return err
		}
		return s.showPeople(w, r, c, 200, peoplePage{Secret: secret})
	default:
		return badRequest("the action is unknown")
	}
	if t := texts(err); t != nil {
		return s.showPeople(w, r, c, 422, peoplePage{Errors: t, Email: f("email")})
	} else if err != nil {
		return err
	}
	//nolint:gosec // always a path on this site: it starts with /p/
	http.Redirect(w, r, "/p/"+c.project+"/people", http.StatusSeeOther)
	return nil
}

func (s *Server) saveMember(r *http.Request, c *call, in store.Member) error {
	if a, err := mail.ParseAddress(in.Email); err != nil || a.Address != in.Email || len(in.Email) > 254 {
		return field("email", "is not a valid address")
	}
	if in.Role != auth.None && (!in.Role.Valid() || in.Role == auth.Proxy) {
		return field("role", "must be viewer, operator, approver or admin, or empty to remove")
	}
	return s.Store.SetMember(r.Context(), c.project, in.Email, in.Role, c.who.Label)
}

type tokenInput struct {
	Name string    `json:"name"`
	Role auth.Role `json:"role"`
	Days int       `json:"days"`
}

func (s *Server) newToken(r *http.Request, c *call, in tokenInput) (secret string, t store.Token, err error) {
	var errs []error
	if !nameRe.MatchString(in.Name) {
		errs = append(errs, field("name", "must be lowercase letters, digits and dashes"))
	}
	if !in.Role.Valid() {
		errs = append(errs, field("role", "must be viewer, operator, approver, admin or proxy"))
	}
	if in.Days < 1 || in.Days > 365 {
		errs = append(errs, field("days", "must be between 1 and 365"))
	}
	if err := errors.Join(errs...); err != nil {
		return "", t, err
	}
	// The creator stays answerable, so a token can't stand in for a second person.
	return s.Store.CreateToken(r.Context(), c.project, in.Name, in.Role, time.Duration(in.Days)*24*time.Hour, c.who.Person, c.who.Label)
}
