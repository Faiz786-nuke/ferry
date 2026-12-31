package target

import (
	"bytes"
	"context"
	_ "embed" // for the switch
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"ferry/internal/convert/sandbox"
)

// Change is one small mistake that was put into the new code on purpose. The
// recorded requests should notice it.
type Change struct {
	ID   int
	File string
	Line int
	What string
}

//go:embed skeleton/switch.go.txt
var switchGo string

const switchImport = `; import ferryswitch "service/internal/ferryswitch"`

type insert struct {
	at   int
	text string
	id   int // 0 for text that belongs to no change
}

type mutator struct {
	src   []byte
	fset  *token.FileSet
	file  string
	next  *int
	drop  map[int]bool
	ins   []insert
	found []Change
}

func (m *mutator) off(p token.Pos) int { return m.fset.Position(p).Offset }

func (m *mutator) text(n ast.Node) string { return string(m.src[m.off(n.Pos()):m.off(n.End())]) }

// wrap puts text around a piece of code. "#" stands for the number. The texts
// have line breaks because the compiler gives no column after the 255th.
func (m *mutator) wrap(n ast.Node, before, after, what string) {
	*m.next++
	id := *m.next
	if m.drop[id] {
		return
	}
	num := strconv.Itoa(id)
	m.ins = append(m.ins, insert{m.off(n.Pos()), strings.ReplaceAll(before, "#", num), id}, insert{m.off(n.End()), strings.ReplaceAll(after, "#", num), -id})
	m.found = append(m.found, Change{id, m.file, m.fset.Position(n.Pos()).Line, what})
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 70 {
		return string(r[:70]) + "..."
	}
	return s
}

// silent calls only write logs or error texts that no client sees.
func silent(c *ast.CallExpr) bool {
	s, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := s.X.(*ast.Ident)
	return ok && (x.Name == "slog" || x.Name == "log" || x.Name == "errors" && s.Sel.Name == "New" || x.Name == "fmt" && s.Sel.Name == "Errorf")
}

func (m *mutator) visit(n ast.Node) bool {
	switch x := n.(type) {
	case *ast.ImportSpec, *ast.StructType, *ast.Comment:
		return false
	case *ast.GenDecl:
		return x.Tok == token.VAR
	case *ast.CallExpr:
		return !silent(x)
	case *ast.BlockStmt:
		m.statements(x.List)
	case *ast.CaseClause:
		m.statements(x.Body)
	case *ast.IfStmt:
		if _, both := x.Cond.(*ast.BinaryExpr); !both || !logical(x.Cond) {
			m.wrap(x.Cond, "ferryswitch.On(#) != (\n", ")", "turn the condition around: "+oneLine(m.text(x.Cond)))
		}
	case *ast.BinaryExpr:
		return m.binary(x)
	case *ast.BasicLit:
		switch x.Kind {
		case token.INT:
			m.wrap(x, "ferryswitch.Int(#,\n", ")", "one more than "+x.Value)
		case token.STRING:
			m.wrap(x, "ferryswitch.Text(#,\n", ")", "another text than "+oneLine(x.Value))
		}
	}
	return true
}

func logical(e ast.Expr) bool {
	b, ok := e.(*ast.BinaryExpr)
	return ok && (b.Op == token.LAND || b.Op == token.LOR)
}

func (m *mutator) binary(x *ast.BinaryExpr) bool {
	a, b := m.text(x.X), m.text(x.Y)
	switch x.Op {
	case token.LAND, token.LOR:
		for _, e := range []ast.Expr{x.X, x.Y} {
			if inner, ok := e.(*ast.BinaryExpr); ok && inner.Op == x.Op {
				continue // its own parts are changed one by one
			}
			before := "(ferryswitch.On(#) || (\n"
			if x.Op == token.LOR {
				before = "(!ferryswitch.On(#) && (\n"
			}
			m.wrap(e, before, "))", "leave out the condition: "+oneLine(m.text(e)))
		}
	case token.LSS, token.GTR:
		m.wrap(x, "(", " || ferryswitch.On(#) && ("+a+") == ("+b+"))", fmt.Sprintf("%s= in place of %s: %s", x.Op, x.Op, oneLine(m.text(x))))
	case token.LEQ, token.GEQ:
		m.wrap(x, "(", " && !(ferryswitch.On(#) && ("+a+") == ("+b+")))", fmt.Sprintf("%s in place of %s: %s", x.Op.String()[:1], x.Op, oneLine(m.text(x))))
	case token.ADD:
		// One change is enough for a text that is put together from parts.
		if t := firstText(x); t != nil {
			m.wrap(t, "ferryswitch.Text(#,\n", ")", "another text than "+oneLine(t.Value))
			ast.Inspect(x, func(n ast.Node) bool {
				if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
					return false
				}
				if c, ok := n.(*ast.CallExpr); ok {
					ast.Inspect(c, m.visit)
					return false
				}
				return true
			})
			return false
		}
	}
	return true
}

func firstText(e ast.Expr) *ast.BasicLit {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			return x
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			if t := firstText(x.X); t != nil {
				return t
			}
			return firstText(x.Y)
		}
	}
	return nil
}

func (m *mutator) statements(list []ast.Stmt) {
	for _, s := range list {
		switch x := s.(type) {
		case *ast.ExprStmt:
			if c, ok := x.X.(*ast.CallExpr); ok && silent(c) {
				continue
			}
		case *ast.AssignStmt:
			blank := !slices.ContainsFunc(x.Lhs, func(e ast.Expr) bool { i, ok := e.(*ast.Ident); return !ok || i.Name != "_" })
			if x.Tok == token.DEFINE || blank {
				continue
			}
		case *ast.ReturnStmt:
			if len(x.Results) > 0 {
				continue
			}
		case *ast.IncDecStmt:
		case *ast.BranchStmt:
			if x.Label != nil {
				continue
			}
		default:
			continue
		}
		m.wrap(s, "if !ferryswitch.On(#) {\n", " }", "leave out: "+oneLine(m.text(s)))
	}
}

// handler finds the http.Server, so that Ferry can ask which changes were
// reached.
func (m *mutator) handler(f *ast.File) (found bool) {
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if t, ok := c.Type.(*ast.SelectorExpr); !ok || t.Sel.Name != "Server" {
			return true
		}
		for _, e := range c.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok && m.text(kv.Key) == "Handler" {
				m.ins = append(m.ins, insert{m.off(kv.Value.Pos()), "ferryswitch.Handler(", 0}, insert{m.off(kv.Value.End()), ")", 0})
				found = true
			}
		}
		return true
	})
	return found
}

// span is where a change ended up in the changed file.
type span struct{ id, from, to int }

func (m *mutator) apply() (string, []span) {
	// Text at the same place: ends come before starts, inner ends before outer
	// ones, and outer starts before inner ones. The list has the outer first.
	type item struct {
		insert
		n int
	}
	var l []item
	for i, x := range m.ins {
		l = append(l, item{x, i})
	}
	end := func(x item) bool { return x.id < 0 || x.id == 0 && x.text == ")" }
	slices.SortStableFunc(l, func(a, b item) int {
		switch {
		case a.at != b.at:
			return a.at - b.at
		case end(a) != end(b):
			if end(a) {
				return -1
			}
			return 1
		case end(a):
			return b.n - a.n
		}
		return a.n - b.n
	})
	var b strings.Builder
	open, last := map[int]int{}, 0
	var spans []span
	for _, x := range l {
		b.Write(m.src[last:x.at])
		last = x.at
		if x.id > 0 {
			open[x.id] = b.Len()
		}
		b.WriteString(x.text)
		if x.id < 0 {
			spans = append(spans, span{-x.id, open[-x.id], b.Len()})
		}
	}
	b.Write(m.src[last:])
	return b.String(), spans
}

// mutate puts every change except the dropped ones into the code. A setting
// turns one of them on when the program starts.
func mutate(files []sandbox.File, drop map[int]bool) (out []sandbox.File, all []Change, spans map[string][]span, err error) {
	next, wrapped := 0, false
	spans = map[string][]span{}
	for _, f := range files {
		if path.Ext(f.Path) != ".go" || strings.HasSuffix(f.Path, "_test.go") {
			if !strings.HasSuffix(f.Path, "_test.go") {
				out = append(out, f)
			}
			continue
		}
		fset := token.NewFileSet()
		tree, err := parser.ParseFile(fset, f.Path, f.Data, parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, nil, err
		}
		m := &mutator{src: f.Data, fset: fset, file: f.Path, next: &next, drop: drop}
		wrapped = m.handler(tree) || wrapped
		if f.Path != "main.go" || !skeletonMain(f.Data) {
			for _, d := range tree.Decls {
				ast.Inspect(d, m.visit)
			}
		}
		if len(m.ins) > 0 {
			m.ins = append(m.ins, insert{m.off(tree.Name.End()), switchImport, 0})
		}
		text, sp := m.apply()
		out = append(out, sandbox.File{Path: f.Path, Data: []byte(text)})
		all, spans[f.Path] = append(all, m.found...), sp
	}
	if !wrapped {
		return nil, nil, nil, errors.New("the new service needs an http.Server with a Handler, as in Ferry's main.go")
	}
	out = append(out, sandbox.File{Path: "internal/ferryswitch/switch.go", Data: []byte(switchGo)})
	return out, all, spans, nil
}

var (
	databaseName = regexp.MustCompile(`os\.Getenv\("(\w+)"\)`)
	poolSize     = regexp.MustCompile(`(cfg\.MaxConns = )[1-9]\d*\n`)
)

// skeletonMain reports whether main.go is still the one that Ferry wrote. Only
// the pool size may differ, because the guide asks to set it.
func skeletonMain(b []byte) bool {
	m := databaseName.FindSubmatch(b)
	if m == nil {
		return false
	}
	want := strings.ReplaceAll(mainGo, "{{DATABASE_ENV}}", string(m[1]))
	same := []byte("${1}N\n")
	return bytes.Equal(poolSize.ReplaceAll(b, same), poolSize.ReplaceAll([]byte(want), same))
}

var compilerError = regexp.MustCompile(`(?m)^(?:vet: )?(?:\./)?([\w./-]+\.go):(\d+)(?::(\d+))?: `)

// drops finds the changes that the compiler refused: a number that has to be a
// constant, for example. Those aren't mistakes that a person could make.
func drops(output string, files []sandbox.File, spans map[string][]span, drop map[int]bool) (n int) {
	for _, m := range compilerError.FindAllStringSubmatch(output, -1) {
		i := slices.IndexFunc(files, func(f sandbox.File) bool { return f.Path == m[1] })
		if i < 0 {
			continue
		}
		line, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		at := 0
		for range line - 1 {
			at += bytes.IndexByte(files[i].Data[at:], '\n') + 1
		}
		lineEnd := at + bytes.IndexByte(append(slices.Clone(files[i].Data[at:]), '\n'), '\n')
		best := span{}
		for _, s := range spans[m[1]] {
			if p := at + col - 1; col > 0 && s.from <= p && p < s.to && (best.id == 0 || s.to-s.from < best.to-best.from) && !drop[s.id] {
				best = s
			}
		}
		if best.id != 0 {
			drop[best.id] = true
			n++
			continue
		}
		for _, s := range spans[m[1]] { // the error is next to its cause
			if s.from < lineEnd && s.to > at && !drop[s.id] {
				drop[s.id] = true
				n++
			}
		}
	}
	return n
}

func (golang) BuildChanged(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (*Changed, error) {
	drop := map[int]bool{}
	for range 12 {
		out, all, spans, err := mutate(files, drop)
		if err != nil {
			return nil, err
		}
		b, err := build(ctx, s, out, sandbox.GoImage, goEnv, "gobuild", "go build -trimpath -gcflags=-e -o /out/service .")
		var be *BuildError
		if !errors.As(err, &be) {
			if err != nil {
				return nil, err
			}
			_, every, _, err := mutate(files, nil)
			return &Changed{b, all, slices.DeleteFunc(every, func(c Change) bool { return !drop[c.ID] })}, err
		}
		if drops(be.Output, out, spans, drop) == 0 {
			return nil, fmt.Errorf("put deliberate changes into the new code: %.1000s", be.Output)
		}
	}
	return nil, errors.New("couldn't put deliberate changes into the new code")
}
