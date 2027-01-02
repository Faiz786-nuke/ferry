package convert

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"ferry/internal/codeview"
	"ferry/internal/convert/sandbox"
)

// codeFile is for the dashboard, which shows both services side by side.
const codeFile = "code.json"

func texts(files []sandbox.File) codeview.Files {
	out := codeview.Files{}
	for _, f := range files {
		out[f.Path] = string(f.Data)
	}
	return out
}

var (
	goModule = regexp.MustCompile(`(?m)^(?:require )?\s*([a-z0-9.-]+\.[a-z]+/\S+) v`)
	crate    = regexp.MustCompile(`(?m)^([a-z][a-z0-9_-]*) = `)
)

// dependencies counts the modules that the code really uses. Ferry's go.mod and
// Cargo.toml list everything that is allowed.
func dependencies(f codeview.Files) (n int) {
	var code strings.Builder
	for name, text := range f {
		if strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".rs") {
			code.WriteString(text + "\n")
		}
	}
	for _, m := range goModule.FindAllStringSubmatch(f["go.mod"], -1) {
		if strings.Contains(code.String(), `"`+m[1]) {
			n++
		}
	}
	_, list, _ := strings.Cut(f["Cargo.toml"], "[dependencies]")
	list, _, _ = strings.Cut(list, "\n[")
	for _, m := range crate.FindAllStringSubmatch(list, -1) {
		if regexp.MustCompile(`\b` + strings.ReplaceAll(m[1], "-", "_") + `(::|!| as )`).MatchString(code.String()) {
			n++
		}
	}
	return n
}

// sideBySide matches the code that each route ran in the old service with the
// functions that it reached in the new one.
func (s *State) sideBySide(p *Proof, old, files []sandbox.File) codeview.Comparison {
	o, n := texts(old), texts(files)
	c := codeview.Comparison{Made: time.Now().UTC().Truncate(time.Second), Code: p.Code, Old: o.Describe(), New: n.Describe()}
	c.Old.Framework, c.Old.Dependencies, c.New.Dependencies = s.Uses, len(s.Packages), dependencies(n)
	for side, sp := range map[*codeview.Service]Speed{&c.Old: p.Old, &c.New: p.New} {
		side.PerSecond, side.P95, side.Memory = sp.PerSecond, float64(sp.P95)/1e6, sp.Memory
	}
	hide := map[codeview.Span]bool{}
	for _, x := range s.Secrets {
		for name := range o {
			var line int
			if rest, ok := strings.CutPrefix(x.Where, name+":"); ok {
				if _, err := fmt.Sscan(rest, &line); err == nil {
					hide[codeview.Span{File: name, From: line, To: line}] = true
				}
			}
		}
	}
	span := func(l Lines) codeview.Span { return codeview.Span(l) }
	var was, is [][]codeview.Span
	for i, r := range s.Routes {
		var a, b []codeview.Span
		for _, l := range r.Code {
			a = append(a, span(l))
		}
		if r.Skipped == "" {
			for _, l := range p.Routes[i].Code {
				b = append(b, span(l))
			}
		}
		was, is = append(was, a), append(is, n.Functions(b))
	}
	was, wasShared := codeview.Split(was)
	is, isShared := codeview.Split(is)
	c.Shared = codeview.Pair{Old: o.Cut(wasShared, hide), New: n.Cut(isShared, nil)}
	for i, r := range s.Routes {
		x := p.Routes[i]
		c.Routes = append(c.Routes, codeview.Route{Name: r.name(), Result: s.verdict(p, i), Requests: x.Requests, Tried: x.Tried, Noticed: x.Noticed,
			Reasons: slices.Concat(p.Whole, x.Reasons), Pair: codeview.Pair{Old: o.Cut(was[i], hide), New: n.Cut(is[i], nil)}})
	}
	return c
}

// ran notes the new code that each route reached.
func (p *Proof) ran(route int, file string, line int) {
	r := &p.Routes[route]
	if l := (Lines{file, line, line}); !slices.Contains(r.Code, l) {
		r.Code = append(r.Code, l)
	}
}
