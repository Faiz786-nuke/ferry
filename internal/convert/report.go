package convert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"ferry/internal/compare"
	"ferry/internal/convert/sandbox"
	"ferry/internal/migration"
	"ferry/internal/replay"
	"maps"
	"unicode/utf8"
)

// written lists what Ferry adds to the new service. It isn't part of the code
// that is judged.
func (s *State) written() []string {
	return []string{"REPORT.md", codeFile, "migration.json", "Dockerfile", ".dockerignore", s.lang().Test().File, "testdata/ferry.json", "testdata/schema.sql"}
}

// proof is the last proof, if the code is still the same.
func (s *State) proof() *Proof {
	if s.Proof == nil {
		return nil
	}
	files, err := s.lang().Read(s.New)
	files = slices.DeleteFunc(files, func(f sandbox.File) bool { return slices.Contains(s.written(), f.Path) })
	if err != nil || fingerprint(files) != s.Proof.Code {
		return nil
	}
	return s.Proof
}

func (s *State) verdict(p *Proof, i int) string {
	r := s.Routes[i]
	switch {
	case r.Skipped != "":
		return "not converted"
	case p.Proven(i):
		return "proven"
	case p != nil:
		return "not proven"
	case r.Matches:
		return "same answers, not proven yet"
	case r.Tries > 0:
		return "still different"
	}
	return "not compared yet"
}

// Report prints the state of every route.
func (s *State) Report(w io.Writer) {
	p := s.proof()
	for i, r := range s.Routes {
		fmt.Fprintf(w, "%-30s %s\n", r.name(), s.verdict(p, i))
		if r.Skipped != "" {
			fmt.Fprintf(w, "    %s\n", r.Skipped)
		} else if p != nil {
			for _, why := range p.Routes[i].Reasons {
				fmt.Fprintf(w, "    %s\n", why)
			}
		}
	}
	switch {
	case p == nil && s.Proof != nil:
		fmt.Fprintln(w, "\nThe code changed since the last proof. Run: ferry convert prove")
	case p == nil:
		fmt.Fprintln(w, "\nNothing is proven yet. Run: ferry convert prove")
	case len(p.Whole) > 0:
		fmt.Fprintln(w, "\nThis holds back every route:")
		for _, why := range p.Whole {
			fmt.Fprintf(w, "    %s\n", why)
		}
	}
	if p != nil && p.slower() != "" {
		fmt.Fprintf(w, "\n%s\n", p.slower())
	}
}

// slower is a warning if the new service is clearly slower than the old one.
func (p *Proof) slower() string {
	if p.New.PerSecond >= 0.8*p.Old.PerSecond && float64(p.New.P95) <= 1.5*float64(p.Old.P95) {
		return ""
	}
	return fmt.Sprintf("The new service is slower: %.0f requests per second in place of %.0f. Find out why before you move traffic.", p.New.PerSecond, p.Old.PerSecond)
}

// Redeliver writes the files again, for example after a new remark. It does
// nothing without a proof of the current code.
func (s *State) Redeliver(ctx context.Context) error {
	if p := s.proof(); p != nil {
		return s.Deliver(ctx, p)
	}
	return nil
}

// Deliver writes the report, the migration file, tests and a Dockerfile.
func (s *State) Deliver(ctx context.Context, p *Proof) (err error) {
	put := func(name string, data []byte) error {
		file := filepath.Join(s.New, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil { //nolint:gosec // source code, like any other project
			return err
		}
		return os.WriteFile(file, data, 0o644) //nolint:gosec // see above
	}
	spec, notes := s.migration(p)
	b, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	tests, err := s.tests(ctx)
	if err != nil {
		return err
	}
	old, err := Load(ctx, s.Old)
	if err != nil {
		return err
	}
	files, err := s.lang().Read(s.New)
	if err != nil {
		return err
	}
	code, err := json.MarshalIndent(s.sideBySide(p, old.Files, files), "", " ")
	if err != nil {
		return err
	}
	docker, ignore := s.lang().Docker()
	for name, data := range map[string][]byte{"REPORT.md": s.markdown(p, notes, len(tests)), "migration.json": append(b, '\n'), codeFile: append(code, '\n'), "Dockerfile": docker, ".dockerignore": ignore} {
		if err := put(name, data); err != nil {
			return err
		}
	}
	if len(tests) == 0 {
		return nil
	}
	if b, err = json.MarshalIndent(tests, "", " "); err != nil {
		return err
	}
	return errors.Join(put(s.lang().Test().File, bytes.ReplaceAll(s.lang().Test().Data, []byte("{{DATABASE_ENV}}"), []byte(s.Config.DatabaseEnv))), put("testdata/ferry.json", b), put("testdata/schema.sql", s.facts.Schema))
}

func (s *State) markdown(p *Proof, notes []string, tests int) []byte {
	var b bytes.Buffer
	say := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	n := map[string]int{}
	for i := range s.Routes {
		n[s.verdict(p, i)]++
	}
	say("# Result of the conversion\n\nWritten by Ferry on %s, for code with fingerprint `%.12s`. It is out of date as soon as the code changes.\n", p.Time.Format(time.DateOnly), p.Code)
	say("**%d proven, %d not proven, %d not converted.**\n", n["proven"], n["not proven"], n["not converted"])
	say("Proven means: every recorded request got the same answer and changed the same rows, the requests notice at least %d%% of the mistakes that Ferry put into the code on purpose, and no other check found anything. It is strong evidence and not a mathematical proof. Behaviour that no request triggers can still differ, so move traffic with the comparison on, starting at 1%%.\n", enoughNoticed)
	say("| Route | Result | Requests | Hidden | Mistakes noticed |\n|---|---|---|---|---|")
	for i, r := range s.Routes {
		x := p.Routes[i]
		if r.Skipped != "" {
			say("| `%s` | not converted | %d | %d | |", strings.ReplaceAll(r.name(), "|", "\\|"), x.Requests, x.Hidden)
			continue
		}
		say("| `%s` | %s | %d | %d | %d of %d |", strings.ReplaceAll(r.name(), "|", "\\|"), s.verdict(p, i), x.Requests, x.Hidden, x.Noticed, x.Tried)
	}
	list := func(title string, l []string) {
		if len(l) == 0 {
			return
		}
		say("\n%s\n", title)
		for _, x := range l {
			say("- %s", strings.ReplaceAll(x, "\n", "\n  "))
		}
	}
	list("## This holds back every route", p.Whole)
	for i, r := range s.Routes {
		list(fmt.Sprintf("## Why `%s` isn't proven", r.name()), p.Routes[i].Reasons)
	}
	say("\n## Speed\n\nReading requests from 16 clients for 5 seconds each, on one computer and through Ferry's relay. Compare the two columns and nothing else.\n")
	say("| | Old | New |\n|---|---|---|\n| Requests per second | %.0f | %.0f |\n| 95%% are faster than | %s | %s |\n| Most memory used | %d MB | %d MB |\n| Failed | %d | %d |",
		p.Old.PerSecond, p.New.PerSecond, p.Old.P95.Round(100*time.Microsecond), p.New.P95.Round(100*time.Microsecond), p.Old.Memory>>20, p.New.Memory>>20, p.Old.Failed, p.New.Failed)
	if w := p.slower(); w != "" {
		say("\n**%s**", w)
	}
	if p.OldStopped != "" {
		say("\n## The old service stops when the database fails\n\nIt %s. The new one keeps running, answers errors and recovers, so this part couldn't be compared. This happens in Node.js if nothing handles the pool's `error` event.", p.OldStopped)
	}
	list("## Remarks about the old service, such as suspected bugs\n\nThe new service repeats them unless it says otherwise here.", s.Notes)
	var unseen []string
	for _, r := range p.Routes {
		for _, u := range r.Unnoticed {
			if !slices.Contains(unseen, u) {
				unseen = append(unseen, u)
			}
		}
	}
	list("## Mistakes that no request noticed\n\nSome make no difference. For the others, add a request.", unseen)
	list("## New code that no request ran\n\nMostly handling of rare errors. Review it by hand.", p.Unreached)
	var gaps []string
	for _, a := range s.Accepted {
		gaps = append(gaps, fmt.Sprintf("%s:%d `%s`: %s", a.File, a.Line, strings.ReplaceAll(short(a.Code, 80), "`", "'"), a.Reason))
	}
	list("## Old code that no request ran, accepted for a reason", gaps)
	list("## Fields that can't be compared, because they change too much", s.unstable())
	list("## SQL that is put together from parts\n\nCheck by hand that nothing a client sends ends up in the text.", p.BuiltSQL)
	list("## Lint findings that the code turned off", p.Silenced)
	list("## About migration.json", notes)
	if p.Skipped > 0 {
		say("\n%d more deliberate mistakes weren't tried, to save time.", p.Skipped)
	}
	if p.Refused > 0 {
		say("\n%d deliberate mistakes weren't possible, because the compiler refused them.", p.Refused)
	}
	if tests > 0 {
		settings := ""
		for _, k := range slices.Sorted(maps.Keys(s.Config.Env)) {
			settings += fmt.Sprintf("%s='%s' ", k, strings.ReplaceAll(s.Config.Env[k], "'", `'\''`))
		}
		say("\n## Tests\n\n`%s` repeats %d made-up requests with the old service's answers. Recorded requests are left out, because they can hold personal data. It needs an empty database:\n\n```bash\n%sTEST_DATABASE_URL=postgres://... %s\n```", s.lang().Test().File, tests, settings, s.lang().Test().Command)
	}
	return b.Bytes()
}

func (s *State) unstable() (out []string) {
	for i, v := range s.facts.Volatile {
		for _, p := range v.Unstable {
			if t := s.Routes[s.facts.Cases[i].Route].name() + ": " + general(p); !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	return out
}

var (
	pathParam = regexp.MustCompile(`:(\w+)(\((?:\\.|[^()\\])+\))?`)
	pathRest  = regexp.MustCompile(`\*(\w*)$`)
)

// migration makes the file for the first stage: proven routes move, the others
// stay on the old service.
func (s *State) migration(p *Proof) (spec migration.Spec, notes []string) {
	last := len(s.Routes) - 1
	spec = migration.Spec{Legacy: migration.Upstream{URL: "http://old-service:3000"}, Candidate: migration.Upstream{URL: "http://new-service:3000"},
		UnlistedStayOnOld: !p.Proven(last)}
	notes = append(notes, "Fill in the two addresses.")
	for i, r := range s.Routes[:last] {
		path := pathParam.ReplaceAllString(r.Path, "{$1}")
		if m := pathRest.FindStringSubmatchIndex(path); m != nil {
			name := path[m[2]:m[3]]
			if name == "" {
				name = "rest"
			}
			path = path[:m[0]] + "{" + name + "...}"
		}
		if path == "" || r.Method == "*" || strings.ContainsAny(path, "*?+()") || strings.Contains(strings.NewReplacer("{", "", "}", "").Replace(path), ":") || strings.Contains(path, "{/") {
			notes = append(notes, fmt.Sprintf("`%s` can't be written as a route there, so everything unlisted stays on the old service.", r.name()))
			spec.UnlistedStayOnOld = true
			continue
		}
		m := migration.Route{Method: r.Method, Path: path, StayOnOld: !p.Proven(i), ReadOnly: r.Method == http.MethodGet && s.onlyReads(i)}
		for n, c := range s.facts.Cases {
			if c.Route != i || m.StayOnOld {
				continue
			}
			for list, ps := range map[*[]string][][]string{&m.FormFields: s.facts.Volatile[n].Form, &m.IgnoreFields: s.facts.Volatile[n].Unstable} {
				for _, f := range ps {
					if g := general(f[1:]); f[0] == "body" && len(f) > 1 && !slices.Contains(*list, g) {
						*list = append(*list, g)
					}
				}
			}
			for h := range s.facts.Trace.Steps[n].Header {
				volatile := slices.ContainsFunc(append(s.facts.Volatile[n].Form, s.facts.Volatile[n].Unstable...), func(f []string) bool { return f[0] == "header" && f[1] == h })
				if !volatile && !slices.Contains(m.CompareHeaders, h) {
					m.CompareHeaders = append(m.CompareHeaders, h)
				}
			}
		}
		slices.Sort(m.FormFields)
		slices.Sort(m.IgnoreFields)
		slices.Sort(m.CompareHeaders)
		spec.Routes = append(spec.Routes, m)
	}
	if spec.PartlyMoved() {
		notes = append(notes, "Some requests stay on the old service, so keep it running. The database can't move until everything has moved.")
	}
	return spec.WithDefaults(), notes
}

func (s *State) onlyReads(route int) bool {
	for i, c := range s.facts.Cases {
		if c.Route == route && len(s.facts.Trace.Steps[i].Rows) > 0 {
			return false
		}
	}
	return true
}

// testCase is one made-up request with the answer of the old service.
type testCase struct {
	Method   string            `json:"method"`
	Path     string            `json:"path"`
	Header   map[string]string `json:"header,omitempty"`
	Body     string            `json:"body,omitempty"`
	Status   int               `json:"status"`
	Headers  map[string]string `json:"headers,omitempty"`
	Answer   any               `json:"answer"`
	Changing []string          `json:"changing,omitempty"`
}

var refs = regexp.MustCompile(`\{\{(\d{1,6})\.`)

// tests runs the made-up requests alone on the old service, because their
// answers can depend on recorded ones that ran before.
// existing cuts a path at the first value that isn't an object or a list. The
// judge also looks inside sign-in tokens, which are texts in the answer.
func existing(v any, path []string) []string {
	for i, k := range path {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			n, err := strconv.Atoi(k)
			if err != nil || n >= len(x) {
				return path[:i]
			}
			v = x[n]
		default:
			return path[:i]
		}
	}
	return path
}

var wholeRef = regexp.MustCompile(`\{\{\d+\.body\.[^{}]+\}\}`)

// asSent writes an address the way Go sends it, for example \ as %5C. A test in
// another language would send something else, and get another answer.
func asSent(path string) string {
	var found []string
	u, err := url.Parse("http://service" + wholeRef.ReplaceAllStringFunc(path, func(m string) string {
		found = append(found, m)
		return fmt.Sprintf("ferry.ref.%d.", len(found))
	}))
	if err != nil {
		return path
	}
	path = u.RequestURI()
	for i, m := range found {
		path = strings.Replace(path, fmt.Sprintf("ferry.ref.%d.", i+1), m, 1)
	}
	return path
}

func (s *State) tests(ctx context.Context) (out []testCase, err error) {
	var reqs []replay.Request
	number := map[int]int{}
	for i, c := range s.facts.Cases {
		if !c.Made || s.Routes[c.Route].Skipped != "" {
			continue
		}
		known := utf8.Valid(c.Body) // the file has texts only
		renumber := func(t string) string {
			return refs.ReplaceAllStringFunc(t, func(m string) string {
				old, _ := strconv.Atoi(m[2 : len(m)-1])
				n, ok := number[old]
				known = known && ok
				return fmt.Sprintf("{{%d.", n)
			})
		}
		q := replay.Request{Method: c.Method, Path: renumber(c.Path), Body: []byte(renumber(string(c.Body))), Header: map[string]string{}}
		for k, v := range c.Header {
			q.Header[k] = renumber(v)
		}
		if known {
			reqs = append(reqs, q)
			number[i+1] = len(reqs)
		}
	}
	if len(reqs) == 0 {
		return nil, nil
	}
	p, err := s.project(ctx)
	if err != nil {
		return nil, err
	}
	err = s.withBox(ctx, func(box *sandbox.Sandbox) error {
		o, err := Install(ctx, box, p)
		if err != nil {
			return err
		}
		tr, v, err := o.Baseline(ctx, reqs)
		if err != nil {
			return err
		}
		for i, q := range reqs {
			st := tr.Steps[i]
			t := testCase{Method: q.Method, Path: asSent(q.Path), Header: q.Header, Body: string(q.Body), Status: st.Status, Headers: map[string]string{}}
			if a, err := compare.Parse(st.Body); err == nil {
				t.Answer = a
			} else {
				t.Answer = string(st.Body)
			}
			maps.Copy(t.Headers, st.Header)
			for _, f := range slices.Concat(v[i].Form, v[i].Unstable) {
				if f[0] == "header" && len(f) > 1 {
					delete(t.Headers, f[1])
				}
				if f[0] != "body" {
					continue
				}
				if c := strings.Join(append([]string{"body"}, existing(t.Answer, f[1:])...), "."); !slices.Contains(t.Changing, c) {
					t.Changing = append(t.Changing, c)
				}
			}
			out = append(out, t)
		}
		return nil
	})
	return out, err
}
