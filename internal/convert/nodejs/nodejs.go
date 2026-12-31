// Package nodejs reads an old service written for Node.js.
package nodejs

import (
	"context"
	_ "embed" // for the hook
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Hook is loaded before the old service. See the comment in the file.
//
//go:embed hook.cjs
var Hook []byte

// Route is one route of the old service. Pattern is set instead of Path for
// routes that use a regular expression.
type Route struct {
	Method  string `json:"method"`
	Path    string `json:"path,omitempty"`
	Pattern string `json:"pattern,omitempty"`
	// Match decides which paths belong to the route, if the framework has other
	// rules than Express.
	Match string `json:"match,omitempty"`
	// Trim says that a slash at the end of the path is dropped first: "one" or "all".
	Trim string `json:"trim,omitempty"`
}

func (r Route) String() string {
	if r.Path == "" {
		return r.Method + " " + r.Pattern
	}
	return r.Method + " " + r.Path
}

func ask(base, what string, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/__ferry/"+what, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the hook answered %d", res.StatusCode)
	}
	return json.Unmarshal(b, out)
}

// Routes asks a service that runs with the hook for its routes. The framework,
// such as "Express 5.1.0", is empty if Ferry doesn't know it.
func Routes(base string) (framework string, routes []Route, err error) {
	var a struct {
		Framework string
		Routes    []Route
	}
	if err := ask(base, "routes", &a); err != nil {
		return "", nil, err
	}
	return a.Framework, a.Routes, nil // in the order that they are tried
}

// Ran is the code that ran since the last question, by file.
type Ran []struct {
	File      string
	Functions [][][3]int
}

// WhatRan asks for the code that ran since the last time.
func WhatRan(base string) (r Ran, err error) { return r, ask(base, "coverage", &r) }

// Queries asks for the SQL that ran since the last time.
func Queries(base string) (sql []string, err error) { return sql, ask(base, "queries", &sql) }

// Sources asks for the files that were loaded.
func Sources(base string) (map[string]Source, error) {
	out := map[string]Source{}
	return out, ask(base, "sources", &out)
}

// Source is a file as it runs, and its source map if it was compiled.
type Source struct{ Text, Map string }

// Coverage adds up which characters of the source ran, and for which requests.
type Coverage struct {
	src  map[string]string
	maps map[string]*sourceMap
	runs map[string][]span
}

type span struct {
	from, to int
	by       int // the request, or -1 for the start of the service
}

// NewCoverage starts empty.
func NewCoverage() *Coverage {
	return &Coverage{src: map[string]string{}, maps: map[string]*sourceMap{}, runs: map[string][]span{}}
}

// Learn adds the source of the files that ran. Node.js counts in UTF-16 units,
// so files with other characters are converted when they are looked at.
func (c *Coverage) Learn(src map[string]Source) {
	for f, s := range src {
		c.src[f] = s.Text
		if s.Map != "" {
			c.maps[f] = readMap(f, s.Map)
		}
	}
}

// Missing lists files that ran but whose source isn't known. Nothing can be
// said about them, so the caller has to stop.
func (c *Coverage) Missing() (out []string) {
	for f := range c.runs {
		if c.src[f] == "" {
			out = append(out, f)
		}
	}
	return out
}

// place translates a line and column into the file that people edit. Code that
// a compiler added has no place.
func (c *Coverage) place(file string, line, col int) (string, int, bool) {
	if m := c.maps[file]; m != nil {
		return m.find(line, col)
	}
	return file, line, true
}

// Add records what ran for one request.
func (c *Coverage) Add(by int, r Ran) {
	for _, f := range r {
		// Inner ranges come after the ones they are in and overrule them.
		type part struct {
			from, to int
			ran      bool
		}
		var parts []part
		for _, fn := range f.Functions {
			for _, x := range fn {
				parts = append(parts, part{x[0], x[1], x[2] > 0})
			}
		}
		slices.SortStableFunc(parts, func(a, b part) int {
			if a.from != b.from {
				return a.from - b.from
			}
			return b.to - a.to
		})
		var edges []int
		for _, p := range parts {
			edges = append(edges, p.from, p.to)
		}
		slices.Sort(edges)
		edges = slices.Compact(edges)
		for i := 0; i+1 < len(edges); i++ {
			ran := false
			for _, p := range parts { // the last match is the innermost
				if p.from <= edges[i] && p.to >= edges[i+1] {
					ran = p.ran
				}
			}
			if ran {
				c.runs[f.File] = append(c.runs[f.File], span{edges[i], edges[i+1], by})
			}
		}
	}
}

// Gap is code that no request reached.
type Gap struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Code string `json:"code"`
	// Next lists the requests that ran the code right before the gap.
	Next []int `json:"-"`
}

var (
	comment = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*`)
	nothing = regexp.MustCompile(`^[\s{}();,]*$`)
)

// Gaps lists the code that never ran, in files that were loaded.
func (c *Coverage) Gaps() (out []Gap) {
	files := make([]string, 0, len(c.runs))
	for f := range c.runs {
		files = append(files, f)
	}
	slices.Sort(files)
	for _, f := range files {
		u := utf16(c.src[f])
		ran := make([]bool, len(u))
		for _, s := range c.runs[f] {
			for i := s.from; i < min(s.to, len(u)); i++ {
				ran[i] = true
			}
		}
		for i := 0; i < len(u); i++ {
			if ran[i] {
				continue
			}
			end := i
			for end < len(u) && !ran[end] {
				end++
			}
			code := string(u[i:end])
			if !nothing.MatchString(comment.ReplaceAllString(code, "")) {
				g := Gap{File: f, Line: 1 + strings.Count(string(u[:i]), "\n"), Code: strings.Join(strings.Fields(code), " ")}
				lead := len(code) - len(strings.TrimLeft(code, " \t\r\n"))
				g.Line += strings.Count(code[:lead], "\n")
				col := 0
				for k := i + len([]rune(code[:lead])) - 1; k >= 0 && u[k] != '\n'; k-- {
					col++
				}
				var known bool
				if g.File, g.Line, known = c.place(f, g.Line, col); !known {
					i = end
					continue
				}
				for _, s := range c.runs[f] {
					if s.from < i && s.to >= i && s.by >= 0 && !slices.Contains(g.Next, s.by) {
						g.Next = append(g.Next, s.by)
					}
				}
				out = append(out, g)
			}
			i = end
		}
	}
	return out
}

// utf16 returns one rune for each UTF-16 unit, so that offsets match.
func utf16(s string) []rune {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		out = append(out, r)
		if r > 0xFFFF {
			out = append(out, -1)
		}
	}
	return out
}

// Lines is a part of a file.
type Lines struct {
	File     string
	From, To int
}

// Lines lists the code that ran for these requests.
func (c *Coverage) Lines(by []int) (out []Lines) {
	ran := map[string]map[int]bool{}
	for f, text := range c.src {
		u := utf16(text)
		hit := make([]bool, len(u))
		for _, s := range c.runs[f] {
			if slices.Contains(by, s.by) {
				for i := s.from; i < min(s.to, len(u)); i++ {
					hit[i] = true
				}
			}
		}
		line, col := 1, 0
		for i, r := range u {
			if hit[i] && r > ' ' {
				if file, l, ok := c.place(f, line, col); ok {
					if ran[file] == nil {
						ran[file] = map[int]bool{}
					}
					ran[file][l] = true
				}
			}
			if col++; r == '\n' {
				line, col = line+1, 0
			}
		}
	}
	for _, f := range slices.Sorted(maps.Keys(ran)) {
		for _, n := range slices.Sorted(maps.Keys(ran[f])) {
			if k := len(out) - 1; k >= 0 && out[k].File == f && n <= out[k].To+2 {
				out[k].To = n
			} else {
				out = append(out, Lines{f, n, n})
			}
		}
	}
	return out
}
