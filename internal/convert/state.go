package convert

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"ferry/internal/convert/nodejs"
	"ferry/internal/convert/sandbox"
	"ferry/internal/convert/target"
	"ferry/internal/convert/trace"
	"ferry/internal/replay"
)

// maxTries is how often a route may fail before Ferry gives up on it.
const maxTries = 12

// Case is one request that both services must answer alike.
type Case struct {
	replay.Request
	// Made requests were made up for testing, so their values may be shown.
	Made bool `json:"made,omitempty"`
	// Hidden requests are only counted. They catch code that was written to
	// pass the visible ones.
	Hidden bool `json:"hidden,omitempty"`
	// Route is an index into State.Routes.
	Route int `json:"route"`
}

// RouteState is the progress of one route. The last one stands for every
// request that matches no route.
type RouteState struct {
	nodejs.Route
	Tries   int  `json:"tries"`
	Matches bool `json:"matches"`
	// Written is set once the route has matched, so a later failure is a relapse.
	Written bool   `json:"written,omitempty"`
	Skipped string `json:"skipped,omitempty"`
	// Code says which lines of the old service ran for this route.
	Code []Lines `json:"code,omitempty"`
	// SQL lists the statements that its requests led to.
	SQL []string `json:"sql,omitempty"`
}

// Lines is a part of a file.
type Lines struct {
	File     string `json:"file"`
	From, To int
}

const otherRequests = "(any other request)"

func (r RouteState) name() string {
	if r.Path == otherRequests {
		return otherRequests
	}
	return r.String()
}

func (r RouteState) open() bool { return !r.Matches && r.Skipped == "" }

// Accepted is unreached code that a person looked at.
type Accepted struct {
	File, Code, Reason string
	Line               int
}

// State is saved between commands, in a folder that isn't part of either
// project and that only the user can read.
type State struct {
	Old      string        `json:"old"`
	New      string        `json:"new"`
	Created  time.Time     `json:"created"`
	Config   Config        `json:"config"`
	Target   string        `json:"target,omitempty"`   // "rust", or nothing for Go
	Uses     string        `json:"uses,omitempty"`     // the framework
	Packages []string      `json:"packages,omitempty"` // that the old service uses
	Routes   []*RouteState `json:"routes"`
	Accepted []Accepted    `json:"accepted,omitempty"`
	Secrets  []Note        `json:"secrets,omitempty"`
	Notes    []string      `json:"notes,omitempty"` // suspected bugs in the old service
	Checks   int           `json:"checks"`
	Proof    *Proof        `json:"proof,omitempty"`
	// Source and Seal are fingerprints of the old service and of facts.json.
	Source string `json:"source"`
	Seal   string `json:"seal"`

	facts facts
	dir   string
	lock  *os.File
}

// facts are what the new service is judged by. They hold real values.
type facts struct {
	Cases    []Case           `json:"cases"`
	Trace    trace.Trace      `json:"trace"`
	Volatile []trace.Volatile `json:"volatile"`
	Gaps     []gap            `json:"gaps,omitempty"`
	Schema   []byte           `json:"schema,omitempty"`
}

type gap struct {
	nodejs.Gap
	Routes []int `json:"routes,omitempty"`
}

// lang is the language of the new service.
func (s *State) lang() target.Language {
	l, err := target.Of(s.Target)
	if err != nil {
		return target.Go // Start refuses other names
	}
	return l
}

func home() (string, error) {
	if d := os.Getenv("FERRY_CONVERT_HOME"); d != "" {
		return d, nil
	}
	d, err := os.UserConfigDir()
	return filepath.Join(d, "ferry", "convert"), err
}

func hash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func fingerprint(files []sandbox.File) string {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%q %s\n", f.Path, hash(f.Data))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Open finds the conversion that a folder belongs to: the old service, the new
// one, or a folder inside either.
func Open(dir string) (*State, error) {
	base, err := home()
	if err != nil {
		return nil, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return nil, err
	}
	if d, err := filepath.EvalSymlinks(dir); err == nil {
		dir = d
	}
	names, err := filepath.Glob(filepath.Join(base, "*", "state.json"))
	if err != nil {
		return nil, err
	}
	var found *State // by the folder of the old service, which can have several
	for _, n := range names {
		b, err := os.ReadFile(n) //nolint:gosec // Ferry's own folder
		if err != nil {
			return nil, err
		}
		var s State
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		if s.dir = filepath.Dir(n); inside(dir, s.New) {
			return &s, s.load()
		}
		if inside(dir, s.Old) {
			if found != nil {
				return nil, fmt.Errorf("this service has two conversions. Go to the folder of a new service: %s or %s", found.New, s.New)
			}
			found = &s
		}
	}
	if found != nil {
		return found, found.load()
	}
	return nil, errors.New("no conversion was started here. Begin with: ferry convert start DIR")
}

func inside(dir, root string) bool {
	return dir == root || strings.HasPrefix(dir, root+string(filepath.Separator))
}

func (s *State) load() error {
	if err := s.hold(); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(s.dir, "facts.json"))
	if err != nil {
		return err
	}
	if hash(b) != s.Seal {
		return errors.New("the recorded answers or rules were changed since Ferry wrote them, so no result would mean anything. Start again with: ferry convert start")
	}
	return json.Unmarshal(b, &s.facts)
}

// hold makes sure that only one command works on a conversion.
func (s *State) hold() error {
	f, err := os.OpenFile(filepath.Join(s.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { //nolint:gosec // a file number is small
		return errors.Join(errors.New("another ferry convert command is still running"), f.Close())
	}
	s.lock = f
	return nil
}

// Close lets other commands continue.
func (s *State) Close() {
	if s.lock != nil {
		_ = s.lock.Close()
	}
}

func write(file string, v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(file+".new", b, 0o600); err != nil {
		return nil, err
	}
	return b, os.Rename(file+".new", file)
}

func (s *State) saveFacts() error {
	b, err := write(filepath.Join(s.dir, "facts.json"), s.facts)
	if err != nil {
		return err
	}
	s.Seal = hash(b)
	return s.save()
}

func (s *State) save() error {
	_, err := write(filepath.Join(s.dir, "state.json"), s)
	return err
}

// Start records what the old service does and writes the skeleton of the new
// one. Values from recorded are never shown, values from made may be.
func Start(ctx context.Context, p *Project, newDir string, recorded, made []replay.Request, language string, again bool) (s *State, err error) {
	if stop, _ := p.Look(); len(stop) > 0 {
		return nil, errors.New("this service can't be converted yet; see: ferry convert check")
	}
	if _, err := target.Of(language); err != nil {
		return nil, err
	}
	if language == "go" {
		language = ""
	}
	if newDir, err = filepath.Abs(newDir); err != nil {
		return nil, err
	}
	if inside(newDir, p.Dir) {
		return nil, errors.New("the new service needs a folder outside the old one")
	}
	base, err := home()
	if err != nil {
		return nil, err
	}
	s = &State{Old: p.Dir, New: newDir, Created: time.Now().UTC(), Config: p.Config, Source: fingerprint(p.Files),
		dir: filepath.Join(base, filepath.Base(p.Dir)+"-"+hash([]byte(p.Dir))[:12])}
	if s.Target = language; language != "" { // next to a conversion to Go
		s.dir += "-" + language
	}
	if _, err := os.Stat(filepath.Join(s.dir, "state.json")); err == nil && !again {
		return nil, errors.New("this conversion was started before. Go on with: ferry convert next. To forget its progress, add: -again")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	if err := s.hold(); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	box, err := sandbox.Open(ctx, s.lang().Images()...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, box.Close()) }()
	if s.Secrets, err = Leaks(ctx, box, p); err != nil {
		return nil, err
	}
	o, err := Install(ctx, box, p)
	if err != nil {
		return nil, err
	}
	framework, routes, err := o.Routes(ctx)
	if err != nil {
		return nil, err
	}
	if len(routes) == 0 {
		return nil, fmt.Errorf("no routes were found. List them in %s; see: ferry convert check", ConfigFile)
	}
	s.Uses, s.Packages = framework, slices.Sorted(maps.Keys(p.Package.Dependencies))
	for _, r := range append(routes, nodejs.Route{Method: "*", Path: otherRequests}) {
		s.Routes = append(s.Routes, &RouteState{Route: r})
	}
	s.facts.Schema = p.Schema
	s.addCases(recorded, false)
	s.addCases(made, true)
	if l, err := os.ReadDir(newDir); err != nil || len(l) == 0 { // keep code from an earlier start
		if err := s.lang().Skeleton(newDir, p.Config.DatabaseEnv); err != nil {
			return nil, err
		}
	}
	if s.New, err = filepath.EvalSymlinks(newDir); err != nil {
		return nil, err
	}
	return s, s.observe(ctx, o)
}

// ReadRequests reads one JSON object per line: a recording made by the proxy,
// or requests written by hand with "json" or "text" in place of "body".
func ReadRequests(r io.Reader) (out []replay.Request, err error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 8<<20)
	for n := 1; sc.Scan(); n++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var q struct {
			replay.Request
			JSON json.RawMessage `json:"json"`
			Text *string         `json:"text"`
		}
		d := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		d.DisallowUnknownFields()
		if err := d.Decode(&q); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		if !strings.HasPrefix(q.Path, "/") || strings.HasPrefix(q.Path, "/__ferry/") || q.Method == "" || q.Method != strings.ToUpper(q.Method) {
			return nil, fmt.Errorf("line %d: needs a method in capitals and a path that starts with /", n)
		}
		if _, err := url.ParseRequestURI(q.Path); err != nil {
			return nil, fmt.Errorf("line %d: the path is malformed. Leave it out: Ferry's proxy and every Go service answer such requests with 400 before any route runs", n)
		}
		if q.Header == nil {
			q.Header = map[string]string{}
		}
		if q.JSON != nil {
			q.Body = q.JSON
			if q.Header["Content-Type"] == "" {
				q.Header["Content-Type"] = "application/json"
			}
		} else if q.Text != nil {
			q.Body = []byte(*q.Text)
		}
		out = append(out, q.Request)
	}
	return out, sc.Err()
}

func (s *State) addCases(reqs []replay.Request, made bool) {
	var routes []nodejs.Route
	for _, r := range s.Routes[:len(s.Routes)-1] {
		routes = append(routes, r.Route)
	}
	m, seen := nodejs.NewMatcher(routes), map[int]int{}
	for _, c := range s.facts.Cases {
		if !c.Made {
			seen[c.Route]++
		}
	}
	for _, q := range reqs {
		c := Case{Request: q, Made: made, Route: m.Find(q.Method, q.Path)}
		if c.Route < 0 {
			c.Route = len(routes)
		}
		if !made { // one in five, spread over the recording
			seen[c.Route]++
			c.Hidden = seen[c.Route]%5 == 0
		}
		s.facts.Cases = append(s.facts.Cases, c)
	}
}

func (s *State) requests() (out []replay.Request) {
	for _, c := range s.facts.Cases {
		out = append(out, c.Request)
	}
	return out
}

// observe runs the old service and stores everything that later checks need.
func (s *State) observe(ctx context.Context, o *Old) (err error) {
	reqs := s.requests()
	cov, sql, err := o.Reached(ctx, reqs)
	if err != nil {
		return err
	}
	if s.facts.Trace, s.facts.Volatile, err = o.Baseline(ctx, reqs); err != nil {
		return err
	}
	s.facts.Gaps = nil
	for _, g := range cov.Gaps() {
		x := gap{Gap: g}
		for _, i := range g.Next {
			if r := s.facts.Cases[i].Route; !slices.Contains(x.Routes, r) {
				x.Routes = append(x.Routes, r)
			}
		}
		s.facts.Gaps = append(s.facts.Gaps, x)
	}
	for i, r := range s.Routes {
		var by []int
		for n, c := range s.facts.Cases {
			if c.Route == i {
				by = append(by, n)
			}
		}
		r.SQL = nil
		for _, n := range by {
			for _, q := range sql[n] {
				if c := s.facts.Cases[n]; c.Hidden {
					continue
				} else if !c.Made {
					q = withoutValues(q)
				}
				if !slices.Contains(r.SQL, q) {
					r.SQL = append(r.SQL, q)
				}
			}
		}
		r.Code = nil
		for _, l := range cov.Lines(by) {
			r.Code = append(r.Code, Lines{l.File, l.From, l.To})
		}
		r.Matches = false // the requests changed, so earlier results don't count
	}
	return s.saveFacts()
}

var valueInSQL = regexp.MustCompile(`(?s)\$(?:[A-Za-z_]\w*)?\$.*?\$(?:[A-Za-z_]\w*)?\$|'(?:[^']|'')*'|(^|[^$\w.])\d+(?:\.\d+)?`)

// withoutValues hides texts and numbers that are written into a query, because
// they can come from a recorded request. Parameters such as $1 stay.
func withoutValues(q string) string { return valueInSQL.ReplaceAllString(q, "${1}?") }

// Add takes made-up requests and records the answers of the old service.
func (s *State) Add(ctx context.Context, reqs []replay.Request) (err error) {
	p, err := s.project(ctx)
	if err != nil {
		return err
	}
	if len(reqs) == 0 || len(s.facts.Cases)+len(reqs) > 5000 {
		return errors.New("add at least one request, and at most 5000 in all")
	}
	s.addCases(reqs, true)
	box, err := sandbox.Open(ctx, s.lang().Images()...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, box.Close()) }()
	o, err := Install(ctx, box, p)
	if err != nil {
		return err
	}
	return s.observe(ctx, o)
}

// project loads the old service again and makes sure that it is the same.
func (s *State) project(ctx context.Context) (*Project, error) {
	p, err := Load(ctx, s.Old)
	if err != nil {
		return nil, err
	}
	if fingerprint(p.Files) != s.Source {
		return nil, errors.New("the old service changed since the start, so its recorded answers may be out of date. Start again with: ferry convert start DIR -again")
	}
	p.Schema = s.facts.Schema
	return p, nil
}

// Skip records that a route stays on the old service.
func (s *State) Skip(name, reason string) error {
	for _, r := range s.Routes {
		if r.name() == name {
			r.Skipped = reason
			return s.save()
		}
	}
	return fmt.Errorf("there is no route %q; see: ferry convert report", name)
}

// Note keeps a remark for the report, such as a suspected bug.
func (s *State) Note(text string) error {
	s.Notes = append(s.Notes, text)
	return s.save()
}

// Accept records that unreached code was looked at.
func (s *State) Accept(place, reason string) error {
	for _, g := range s.openGaps() {
		if fmt.Sprintf("%s:%d", g.File, g.Line) == place {
			s.Accepted = append(s.Accepted, Accepted{File: g.File, Line: g.Line, Code: g.Code, Reason: reason})
			return s.save()
		}
	}
	found := false
	for i, x := range s.Accepted { // a better reason replaces the first one
		if fmt.Sprintf("%s:%d", x.File, x.Line) == place {
			s.Accepted[i].Reason, found = reason, true
		}
	}
	if found {
		return s.save()
	}
	return fmt.Errorf("there is no open gap at %s", place)
}

func (s *State) openGaps() (out []gap) {
	for _, g := range s.facts.Gaps {
		if !slices.ContainsFunc(s.Accepted, func(a Accepted) bool { return a.File == g.File && a.Line == g.Line && a.Code == g.Code }) {
			out = append(out, g)
		}
	}
	return out
}
