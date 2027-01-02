package convert

import (
	"encoding/json"
	"strings"
	"testing"

	"ferry/internal/convert/sandbox"
)

func TestSideBySide(t *testing.T) {
	old := []sandbox.File{{Path: "server.js", Data: []byte("const key = 'the-secret';\nfunction a() {\n  one();\n}\nfunction b() {\n  two();\n}\n")}}
	files := []sandbox.File{
		{Path: "go.mod", Data: []byte("module x\n\nrequire (\n\tgithub.com/jackc/pgx/v5 v5.9.0\n\tgithub.com/redis/go-redis/v9 v9.1.0\n\tgolang.org/x/sys v0.1.0 // indirect\n)\n")},
		{Path: "main.go", Data: []byte("package main\n\nimport _ \"github.com/jackc/pgx/v5/pgxpool\"\n\nfunc all() {\n\tx()\n}\n\nfunc a() {\n\tone()\n}\n")},
	}
	s := &State{Uses: "Express", Packages: []string{"pg"}, Secrets: []Note{{"server.js:1", "may hold a secret"}}, Routes: []*RouteState{
		{Method: "GET", Path: "/a", Code: []Lines{{"server.js", 1, 4}}}, {Method: "GET", Path: "/b", Code: []Lines{{"server.js", 1, 1}, {"server.js", 5, 7}}, Skipped: "later"}}}
	p := &Proof{Code: "abc", Routes: []RouteProof{{Requests: 3, Tried: 2, Noticed: 2}, {}}}
	p.ran(0, "main.go", 6)
	p.ran(0, "main.go", 10)
	p.ran(0, "main.go", 10)

	c := s.sideBySide(p, old, files)
	b, err := json.Marshal(c)
	if err != nil || !c.Valid() {
		t.Fatalf("%v %s", err, b)
	}
	if strings.Contains(string(b), "the-secret") {
		t.Errorf("a secret is in the file: %s", b)
	}
	if c.Old.Dependencies != 1 || c.New.Dependencies != 1 || c.New.Language != "Go" || c.Old.Framework != "Express" {
		t.Errorf("%+v %+v", c.Old, c.New)
	}
	a, later := c.Routes[0], c.Routes[1]
	if a.Result != "proven" || len(a.Old) != 1 || a.Old[0].From != 2 || len(a.New) != 2 || a.New[1].Code != "func a() {\n\tone()\n}" {
		t.Errorf("%+v", a)
	}
	if later.Result != "not converted" || len(later.New) != 0 || len(later.Old) != 1 || len(c.Shared.Old) != 1 {
		t.Errorf("%+v %+v", later, c.Shared)
	}
	p.Whole = []string{"risky code"}
	if r := s.sideBySide(p, old, files).Routes[0]; r.Result != "not proven" || len(r.Reasons) != 1 {
		t.Errorf("%+v", r)
	}
}
