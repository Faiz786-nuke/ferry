package target

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"slices"
	"strings"

	"ferry/internal/convert/sandbox"
)

// BuiltSQL lists SQL that isn't fixed text. The linter's rule for this doesn't
// know pgx. It can be right, with a list of allowed columns for example, so a
// person has to look at it.
func (golang) BuiltSQL(_ context.Context, _ *sandbox.Sandbox, files []sandbox.File) (out []string, err error) {
	fset := token.NewFileSet()
	var trees []*ast.File
	fixed := map[string]bool{}
	for _, f := range files {
		if path.Ext(f.Path) != ".go" || strings.HasSuffix(f.Path, "_test.go") {
			continue
		}
		t, err := parser.ParseFile(fset, f.Path, f.Data, 0)
		if err != nil {
			continue // it doesn't build either
		}
		trees = append(trees, t)
		for _, d := range t.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
				for _, s := range g.Specs {
					for _, n := range s.(*ast.ValueSpec).Names {
						fixed[n.Name] = true
					}
				}
			}
		}
	}
	var constant func(ast.Expr) bool
	constant = func(e ast.Expr) bool {
		switch x := e.(type) {
		case *ast.BasicLit:
			return true
		case *ast.Ident: // a local variable with the same name isn't fixed
			return fixed[x.Name] && (x.Obj == nil || x.Obj.Kind == ast.Con)
		case *ast.ParenExpr:
			return constant(x.X)
		case *ast.BinaryExpr:
			return constant(x.X) && constant(x.Y)
		}
		return false
	}
	for _, t := range trees {
		ast.Inspect(t, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) < 1 {
				return true
			}
			s, ok := c.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			i := 1 // after the context
			if s.Sel.Name == "Queue" {
				i = 0
			}
			if slices.Contains([]string{"Query", "QueryRow", "Exec", "Prepare", "Queue"}, s.Sel.Name) && len(c.Args) > i && !constant(c.Args[i]) {
				p := fset.Position(c.Args[i].Pos())
				out = append(out, fmt.Sprintf("%s:%d", p.Filename, p.Line))
			}
			return true
		})
	}
	return out, nil
}
