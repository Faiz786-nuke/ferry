package httpapi

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ferry/internal/httpx"
	"ferry/internal/migration"
	"ferry/internal/ops"
	"ferry/internal/perf"
	"ferry/internal/routing"
	"ferry/internal/store"
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func field(name, msg string) error { return &migration.FieldError{Field: name, Message: msg} }

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request, c *call) error {
	ps, err := s.Store.ProjectsFor(r.Context(), c.who)
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]any{"projects": ps})
}

func (s *Server) listMigrations(w http.ResponseWriter, r *http.Request, c *call) error {
	ms, err := s.Store.Migrations(r.Context(), c.project)
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]any{"migrations": ms})
}

type migrationInput struct {
	Name string         `json:"name"`
	Spec migration.Spec `json:"spec"`
}

func (s *Server) checkSpec(spec migration.Spec) (migration.Spec, error) {
	spec = spec.WithDefaults()
	errs := []error{spec.Validate()}
	check := func(f, u string) {
		if !httpx.AllowedUpstream(s.UpstreamAllow, u) {
			errs = append(errs, field(f, "is not on this server's list of allowed upstream addresses"))
		}
	}
	check("legacy.url", spec.Legacy.URL)
	check("candidate.url", spec.Candidate.URL)
	if spec.Data != nil {
		check("data.candidate_url", spec.Data.CandidateURL)
	}
	return spec, errors.Join(errs...)
}

func (s *Server) create(r *http.Request, c *call, in migrationInput) (migration.Migration, error) {
	spec, err := s.checkSpec(in.Spec)
	if !nameRe.MatchString(in.Name) {
		err = errors.Join(field("name", "must be lowercase letters, digits and dashes"), err)
	}
	if err != nil {
		return migration.Migration{}, err
	}
	return s.Store.CreateMigration(r.Context(), c.project, in.Name, spec, c.who.Label)
}

func (s *Server) createMigration(w http.ResponseWriter, r *http.Request, c *call) error {
	var in migrationInput
	if err := decode(w, r, &in); err != nil {
		return err
	}
	m, err := s.create(r, c, in)
	if err != nil {
		return err
	}
	return reply(w, 201, m)
}

func (s *Server) getMigration(w http.ResponseWriter, r *http.Request, c *call) error {
	m, err := s.Store.Migration(r.Context(), c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	return reply(w, 200, m)
}

func (s *Server) updateMigration(w http.ResponseWriter, r *http.Request, c *call) error {
	var in struct {
		Version int64          `json:"version"`
		Spec    migration.Spec `json:"spec"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	spec, err := s.checkSpec(in.Spec)
	if in.Version < 1 {
		err = errors.Join(field("version", "is required"), err)
	}
	if err != nil {
		return err
	}
	if _, err := s.Store.Migration(r.Context(), c.project, r.PathValue("id")); err != nil {
		return err
	}
	m, err := s.Store.Mutate(r.Context(), store.Change{ID: r.PathValue("id"), Version: in.Version, Actor: c.who.Label,
		Action: "migration.updated", Apply: func(m *migration.Migration) error {
			if m.Phase != migration.Draft {
				return &ops.Refused{Why: "the configuration can only change before the migration starts"}
			}
			m.Spec = spec
			return nil
		}})
	if err != nil {
		return err
	}
	return reply(w, 200, m)
}

// Status is everything a person needs to judge a migration.
type Status struct {
	Migration   migration.Migration   `json:"migration"`
	Weight      int                   `json:"weight"`
	Next        string                `json:"next"`
	Observation migration.Observation `json:"observation"`
	Data        *store.DataStatus     `json:"data,omitempty"`
	Proxies     []store.Proxy         `json:"proxies"`
	Steps       []store.CutoverStep   `json:"cutover_steps"`
	Forecast    migration.Forecast    `json:"forecast"`
}

func (s *Server) status(r *http.Request, project, id string) (st Status, err error) {
	ctx := r.Context()
	if st.Migration, err = s.Store.Migration(ctx, project, id); err != nil {
		return st, err
	}
	m := st.Migration
	st.Weight = m.Weight()
	if st.Observation, err = s.Store.Observe(ctx, m); err != nil {
		return st, err
	}
	now := time.Now()
	st.Next, st.Forecast = migration.Decide(m, st.Observation, now).Reason, migration.Predict(m, st.Observation, now)
	if m.Phase == migration.Cutover || m.Phase == migration.RollingBack {
		st.Next = "switching databases"
	} else if m.Phase == migration.Draft {
		st.Next = "waiting for a person to start"
	} else if m.Phase.Terminal() {
		st.Next = "nothing left to do"
	}
	if st.Proxies, err = s.Store.Proxies(ctx, id); err != nil {
		return st, err
	}
	if st.Steps, err = s.Store.CutoverSteps(ctx, id); err != nil {
		return st, err
	}
	d, err := s.Store.DataStatus(ctx, id)
	if err == nil {
		st.Data = &d
	} else if !errors.Is(err, store.ErrNotFound) {
		return st, err
	}
	return st, nil
}

func (s *Server) getStatus(w http.ResponseWriter, r *http.Request, c *call) error {
	st, err := s.status(r, c.project, r.PathValue("id"))
	if err != nil {
		return err
	}
	return reply(w, 200, st)
}

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request, c *call) error {
	before, err := beforeParam(r)
	if err != nil {
		return err
	}
	ev, err := s.Store.Events(r.Context(), c.project, r.PathValue("id"), before, 100)
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]any{"events": ev})
}

func (s *Server) do(r *http.Request, c *call, version int64, action, reason string) (migration.Migration, error) {
	perm, ok := ops.Permission(ops.Action(action))
	if !ok {
		return migration.Migration{}, field("action", "is unknown")
	}
	if len(reason) > 500 {
		return migration.Migration{}, field("reason", "must be at most 500 characters")
	}
	if !c.role.Can(perm) {
		return migration.Migration{}, errForbidden
	}
	// Proves that the migration belongs to the project the role was checked for.
	if _, err := s.Store.Migration(r.Context(), c.project, r.PathValue("id")); err != nil {
		return migration.Migration{}, err
	}
	return ops.Do(r.Context(), s.Store, r.PathValue("id"), version, ops.Action(action), c.who, reason)
}

func (s *Server) act(w http.ResponseWriter, r *http.Request, c *call) error {
	var in struct {
		Action  string `json:"action"`
		Version int64  `json:"version"`
		Reason  string `json:"reason"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	// A rollback must work even if the state changed a moment ago.
	if in.Version < 1 && in.Action != string(ops.Rollback) {
		return field("version", "is required")
	}
	m, err := s.do(r, c, in.Version, in.Action, in.Reason)
	if err != nil {
		return err
	}
	return reply(w, 200, m)
}

func (s *Server) forgetProxy(w http.ResponseWriter, r *http.Request, c *call) error {
	if _, err := s.Store.Migration(r.Context(), c.project, r.PathValue("id")); err != nil {
		return err
	}
	if err := s.Store.ForgetProxy(r.Context(), c.project, r.PathValue("id"), r.PathValue("proxy"), c.who.Label); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

func (s *Server) listMembers(w http.ResponseWriter, r *http.Request, c *call) error {
	ms, err := s.Store.Members(r.Context(), c.project)
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]any{"members": ms})
}

func (s *Server) setMember(w http.ResponseWriter, r *http.Request, c *call) error {
	var in store.Member
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if err := s.saveMember(r, c, in); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request, c *call) error {
	ts, err := s.Store.Tokens(r.Context(), c.project)
	if err != nil {
		return err
	}
	return reply(w, 200, map[string]any{"tokens": ts})
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request, c *call) error {
	var in tokenInput
	if err := decode(w, r, &in); err != nil {
		return err
	}
	secret, t, err := s.newToken(r, c, in)
	if err != nil {
		return err
	}
	return reply(w, 201, map[string]any{"token": secret, "details": t})
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request, c *call) error {
	if err := s.Store.RevokeToken(r.Context(), c.project, r.PathValue("token"), c.who.Label); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

const (
	longPoll = 20 * time.Second
	pollStep = 40 * time.Millisecond
	// lookStep is for a change that was announced but never arrived, which some
	// connection poolers cause. A switch still fits into its time limit then.
	lookStep = 250 * time.Millisecond
)

// proxyConfig answers as soon as the config differs from what the proxy has.
func (s *Server) proxyConfig(w http.ResponseWriter, r *http.Request, c *call) error {
	id := r.URL.Query().Get("migration")
	have, _ := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
	deadline := time.Now().Add(longPoll)
	for {
		changed, look := s.changes.wait()
		m, err := s.Store.Migration(r.Context(), c.project, id)
		if err != nil {
			return err
		}
		if m.Version != have || time.Now().After(deadline) {
			return reply(w, 200, routing.FromMigration(m))
		}
		select {
		case <-r.Context().Done():
			return nil
		case <-changed:
		case <-time.After(look):
		}
	}
}

var proxyIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

func (s *Server) proxyReport(w http.ResponseWriter, r *http.Request, c *call) error {
	id := r.URL.Query().Get("migration")
	var in store.Report
	if err := decode(w, r, &in); err != nil {
		return err
	}
	bad := !proxyIDRe.MatchString(in.ProxyID) || in.Seq < 1 || len(in.HoldID) > 64 || in.Compared < 0 || in.Mismatched < 0 || in.Mismatched > in.Compared
	switch in.HoldState {
	case "", "draining", "drained", "expired":
	default:
		bad = true
	}
	bad = bad || in.BreakerRun.Errors < 0 || in.BreakerRun.Errors > in.BreakerRun.Requests
	for _, sc := range []store.SideCounts{in.Legacy, in.Candidate} {
		bad = bad || sc.Requests < 0 || sc.Errors < 0 || sc.Errors > sc.Requests || len(sc.Hist) != len(store.Buckets)+1
		for _, n := range sc.Hist {
			bad = bad || n < 0
		}
	}
	if bad {
		return badRequest("the report has impossible values")
	}
	m, err := s.Store.Migration(r.Context(), c.project, id)
	if err != nil {
		return err
	}
	if !validAnswers(m, in.Answers) {
		return badRequest("the compared answers have impossible values")
	}
	if err := s.Store.SaveReport(r.Context(), id, in); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}

func validAnswers(m migration.Migration, in []store.Comparison) bool {
	seen := map[string]bool{}
	for _, r := range m.Spec.Routes {
		seen[r.Method+" "+r.Path] = false
	}
	for _, a := range in {
		if again, known := seen[a.Route]; again || !known || a.Compared < 1 || a.Mismatched < 0 || a.Mismatched > a.Compared || len(a.Kinds) > 50 {
			return false
		}
		seen[a.Route] = true
		for k, n := range a.Kinds {
			if k == "" || len(k) > 1000 || !utf8.ValidString(k) || strings.ContainsRune(k, 0) || n < 1 || n > a.Mismatched {
				return false
			}
		}
	}
	return true
}

func (s *Server) proxyPerformance(w http.ResponseWriter, r *http.Request, c *call) error {
	var in perf.Message
	if err := decode(w, r, &in); err != nil {
		return err
	}
	m, err := s.Store.Migration(r.Context(), c.project, r.URL.Query().Get("migration"))
	if err != nil {
		return err
	}
	const day = 24 * 60 * 60
	bad := !proxyIDRe.MatchString(in.ProxyID) || in.Seq < 1 || in.Seconds < 0 || in.Seconds > day || in.Ago < 0 || in.Ago > day
	known := map[string]bool{"": true}
	for _, rt := range m.Spec.Routes {
		known[rt.Method+" "+rt.Path] = true
	}
	type key struct {
		stage perf.Stage
		route string
		isNew bool
	}
	rows := map[key]bool{}
	for _, row := range in.Rows {
		k := key{row.Stage, row.Route, row.New}
		bad = bad || !row.Valid() || !known[row.Route] || rows[k] || (row.Stage != perf.Before && row.Stage != perf.During && row.Stage != perf.After)
		rows[k] = true
	}
	if bad {
		return badRequest("the measurements have impossible values")
	}
	if err := s.Store.SavePerformance(r.Context(), m, in); err != nil {
		return err
	}
	w.WriteHeader(204)
	return nil
}
