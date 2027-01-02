// Package codeview puts the code of the old and the new service next to each
// other, route by route.
package codeview

import (
	"cmp"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Comparison is the code of two services.
type Comparison struct {
	Made   time.Time `json:"made"`
	Code   string    `json:"code"` // fingerprint of the new service
	Old    Service   `json:"old"`
	New    Service   `json:"new"`
	Routes []Route   `json:"routes"`
	// Shared is the code that every route uses.
	Shared Pair `json:"shared"`
}

// Service is what is known about one side.
type Service struct {
	Language     string  `json:"language"`
	Framework    string  `json:"framework,omitempty"`
	Files        int     `json:"files"`
	Lines        int     `json:"lines"`        // without empty ones
	Dependencies int     `json:"dependencies"` // that it names itself
	PerSecond    float64 `json:"per_second,omitempty"`
	P95          float64 `json:"p95_ms,omitempty"`
	Memory       int64   `json:"memory,omitempty"`
}

// Route is one route of both services.
type Route struct {
	Name     string   `json:"name"`
	Result   string   `json:"result"` // proven, not proven or not converted
	Requests int      `json:"requests"`
	Tried    int      `json:"tried"` // deliberate mistakes
	Noticed  int      `json:"noticed"`
	Reasons  []string `json:"reasons,omitempty"`
	Pair
}

// Pair is code of both sides.
type Pair struct {
	Old []Part `json:"old"`
	New []Part `json:"new"`
}

// Part is some lines of a file that belong together.
type Part struct {
	File string `json:"file"`
	From int    `json:"from"`
	Code string `json:"code"`
}

// Lines of a part, numbered.
func (p Part) Lines() []string { return strings.Split(p.Code, "\n") }

// Span is a part of a file before its text is known.
type Span struct {
	File     string
	From, To int
}

// Files holds the text of a service by path.
type Files map[string]string

var languages = map[string]string{".go": "Go", ".rs": "Rust", ".ts": "TypeScript", ".mts": "TypeScript", ".cts": "TypeScript", ".js": "JavaScript", ".mjs": "JavaScript", ".cjs": "JavaScript"}

// Describe counts files and lines of code, without tests.
func (f Files) Describe() (s Service) {
	by := map[string]int{}
	for name, text := range f {
		lang := languages[path.Ext(name)]
		if lang == "" || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "tests/") || strings.HasSuffix(name, ".d.ts") {
			continue
		}
		s.Files++
		n := 0
		for l := range strings.Lines(text) {
			if strings.TrimSpace(l) != "" {
				n++
			}
		}
		s.Lines += n
		by[lang] += n
	}
	for lang, n := range by {
		if n > by[s.Language] || n == by[s.Language] && lang < s.Language {
			s.Language = lang
		}
	}
	return s
}

// Split separates what every route uses from the rest. Less than two routes
// share nothing.
func Split(routes [][]Span) (own [][]Span, shared []Span) {
	type line struct {
		file string
		n    int
	}
	count, used := map[line]int{}, 0
	for _, spans := range routes {
		seen := map[line]bool{}
		for _, s := range spans {
			for n := s.From; n <= s.To; n++ {
				seen[line{s.File, n}] = true
			}
		}
		for l := range seen {
			count[l]++
		}
		if len(seen) > 0 {
			used++
		}
	}
	pick := func(spans []Span, all bool) (out []Span) {
		for _, s := range spans {
			for n := s.From; n <= s.To; n++ {
				if (used > 1 && count[line{s.File, n}] == used) == all {
					out = append(out, Span{s.File, n, n})
				}
			}
		}
		return Merge(out)
	}
	for _, spans := range routes {
		own = append(own, pick(spans, false))
		if shared == nil {
			shared = pick(spans, true)
		}
	}
	return own, shared
}

// Merge sorts spans and joins those that touch or overlap.
func Merge(in []Span) (out []Span) {
	in = slices.Clone(in)
	slices.SortFunc(in, func(a, b Span) int { return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.From, b.From)) })
	for _, s := range in {
		if k := len(out) - 1; k >= 0 && out[k].File == s.File && s.From <= out[k].To+1 {
			out[k].To = max(out[k].To, s.To)
		} else {
			out = append(out, s)
		}
	}
	return out
}

// Cut gives spans their text. Lines in hide are left out, because they hold a
// secret. Spans of only brackets say nothing and are dropped.
func (f Files) Cut(spans []Span, hide map[Span]bool) []Part {
	out := []Part{}
	for _, s := range spans {
		all := strings.Split(strings.ReplaceAll(f[s.File], "\r\n", "\n"), "\n")
		if s.From < 1 || s.From > len(all) {
			continue
		}
		lines := slices.Clone(all[s.From-1 : min(s.To, len(all))])
		for i := range lines {
			if hide[Span{s.File, s.From + i, s.From + i}] {
				lines[i] = "[left out: it may hold a secret]"
			}
		}
		for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
			lines, s.From = lines[1:], s.From+1
		}
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		if text := strings.Join(lines, "\n"); strings.Trim(text, " \t\n(){}[];,") != "" && utf8.ValidString(text) {
			out = append(out, Part{File: s.File, From: s.From, Code: text})
		}
	}
	return out
}

// Functions replaces each line by the whole function around it.
func (f Files) Functions(lines []Span) []Span {
	out := make([]Span, 0, len(lines))
	parsed := map[string][]Span{}
	for _, l := range lines {
		fs, ok := parsed[l.File]
		if !ok {
			if path.Ext(l.File) == ".go" {
				fs = goFunctions(l.File, f[l.File])
			} else {
				fs = rustFunctions(l.File, f[l.File])
			}
			parsed[l.File] = fs
		}
		for _, s := range fs {
			if s.From <= l.From && l.To <= s.To {
				l = s
				break
			}
		}
		out = append(out, l)
	}
	return Merge(out)
}

func goFunctions(name, text string) (out []Span) {
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, name, text, parser.ParseComments)
	if err != nil {
		return nil
	}
	for _, d := range file.Decls {
		from := d.Pos()
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Doc != nil {
			from = fn.Doc.Pos()
		} else if g, ok := d.(*ast.GenDecl); ok && g.Doc != nil {
			from = g.Doc.Pos()
		}
		out = append(out, Span{name, set.Position(from).Line, set.Position(d.End()).Line})
	}
	return out
}

var rustFn = regexp.MustCompile(`^(\s*)(?:pub(?:\([a-z]+\))? )?(?:const )?(?:async )?(?:unsafe )?fn `)

// rustFunctions relies on rustfmt, which the converter insists on: a function
// ends at the next closing bracket with the same indentation.
func rustFunctions(name, text string) (out []Span) {
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		m := rustFn.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		from, to := i, i
		for from > 0 && (strings.HasPrefix(strings.TrimSpace(lines[from-1]), "///") || strings.HasPrefix(strings.TrimSpace(lines[from-1]), "#[")) {
			from--
		}
		if !strings.HasSuffix(lines[i], "}") {
			for to < len(lines)-1 && lines[to] != m[1]+"}" {
				to++
			}
		}
		out = append(out, Span{name, from + 1, to + 1})
		i = to // a function inside belongs to the outer one
	}
	return out
}

// Valid reports whether this can be shown. Sizes are limited by the caller.
func (c Comparison) Valid() bool {
	ok := c.Old.Language != "" && c.New.Language != "" && len(c.Routes) > 0 && len(c.Routes) <= 1000
	pair := func(p Pair) {
		for _, x := range append(slices.Clone(p.Old), p.New...) {
			ok = ok && x.File != "" && x.From > 0 && !strings.ContainsRune(x.Code+x.File, 0)
		}
	}
	pair(c.Shared)
	for _, r := range c.Routes {
		ok = ok && r.Name != "" && slices.Contains([]string{"proven", "not proven", "not converted"}, r.Result) && r.Requests >= 0 && r.Tried >= 0 && r.Noticed >= 0 && r.Noticed <= r.Tried
		pair(r.Pair)
	}
	return ok
}
