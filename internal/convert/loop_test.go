package convert

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"ferry/internal/compare"
)

func put(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The judge must accept the correct service and notice every mistake.
func TestLoop(t *testing.T) {
	box(t) // skips without Docker
	t.Setenv("FERRY_CONVERT_HOME", t.TempDir())

	p := load(t, examples+"orders-node")
	f, err := os.Open(examples + "requests-edge.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	edge, err := ReadRequests(f)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "new")
	s, err := Start(ctx, p, dir, recorded(t, examples+"requests.jsonl"), edge, "go", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("two commands at once: %v", err)
	}
	s.Close()
	if _, err := Start(ctx, p, dir, nil, nil, "", false); err == nil {
		t.Fatal("a second start would have lost the progress")
	}

	try := func() (bool, string, *State) {
		t.Helper()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var b bytes.Buffer
		done, err := s.Try(ctx, &b)
		if err != nil {
			t.Fatal(err)
		}
		return done, b.String(), s
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	var task bytes.Buffer
	if !s.Next(&task) || !strings.Contains(task.String(), "server.js:69") {
		t.Fatalf("the first task should name unreached code:\n%s", task.String())
	}
	s.facts.Gaps = nil
	task.Reset()
	if !s.Next(&task) || !strings.Contains(task.String(), "write POST /orders in Go") || strings.Contains(task.String(), "desk") {
		t.Fatalf("the task is wrong or shows a recorded value:\n%s", task.String())
	}
	s.Close()

	good := map[string]string{}
	for _, n := range []string{"main.go", "routes.go", "orders.go"} {
		good[n] = get(t, examples+"orders-converted/"+n)
		put(t, dir, n, good[n])
	}
	done, out, s := try()
	if !done || strings.Count(out, "same ") != 6 {
		t.Fatalf("the correct service was refused:\n%s", out)
	}

	bugs := map[string]struct{ file, old, new, want string }{
		"length in characters":    {"orders.go", "func units(s string) int { return len(utf16.Encode([]rune(s))) }", "var _ = utf16.Encode\n\nfunc units(s string) int { return len([]rune(s)) }", "POST /orders"},
		"off by one":              {"orders.go", "n <= 200", "n < 200", "POST /orders"},
		"local time":              {"orders.go", "time.Time(t).UTC()", "time.Time(t).UTC().Add(330 * time.Minute)", "created_at"},
		"two decimals":            {"orders.go", `"2006-01-02T15:04:05.000Z"`, `"2006-01-02T15:04:05.00Z"`, "another format"},
		"row not updated":         {"orders.go", "status = $2, updated_at = now()", "status = $2", "updated_at should be a new value"},
		"wrong order of the list": {"orders.go", "ORDER BY id DESC", "ORDER BY id", "GET /orders"},
		"time of the answer": {"orders.go", `o, err := scan(a.db.QueryRow(r.Context(), ` + "`SELECT `+cols+` FROM orders WHERE id = $1`" + `, id))`, `o, err := scan(a.db.QueryRow(r.Context(), ` + "`SELECT `+cols+` FROM orders WHERE id = $1`" + `, id))
	o.CreatedAt = stamp(time.Now())`, "created_at should repeat"},
		"error text":    {"routes.go", `problem{"not found"}`, `problem{"Not found"}`, "(any other request)"},
		"doesn't build": {"orders.go", "package main", "package main\n\nvar x int = \"no\"", "doesn't build"},
		"never listens": {"main.go", "failed <- srv.ListenAndServe()", "select {}", "didn't answer"},
		"ends at once":  {"main.go", "a := &app{}", "a := &app{}\n\tos.Exit(3)", "ended right away"},
	}
	// Every mistake gets its own copy, so that several can run at once.
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for name, c := range bugs {
		src := strings.Replace(good[c.file], c.old, c.new, 1)
		if src == good[c.file] {
			t.Fatalf("%s: the text to change is missing", name)
		}
		v := *s
		v.dir, v.New, v.Routes = t.TempDir(), t.TempDir(), nil
		for _, r := range s.Routes {
			r2 := *r
			v.Routes = append(v.Routes, &r2)
		}
		for _, n := range []string{"go.mod", "go.sum"} {
			put(t, v.New, n, get(t, filepath.Join(dir, n)))
		}
		for n, d := range good {
			put(t, v.New, n, d)
		}
		put(t, v.New, c.file, src)
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			var b bytes.Buffer
			if done, err := v.Try(ctx, &b); err != nil || done || !strings.Contains(b.String(), c.want) {
				t.Errorf("%s: accepted, or badly explained: %v\n%.1500s", name, err, b.String())
			}
		})
	}
	wg.Wait()

	// The hand-written sample of Stage 1 counts characters instead of units.
	put(t, dir, "main.go", get(t, examples+"orders-go/main.go"))
	_ = os.Remove(filepath.Join(dir, "routes.go"))
	_ = os.Remove(filepath.Join(dir, "orders.go"))
	_, out, _ = try()
	if !strings.Contains(out, `"quantity":1.0,`) || !strings.Contains(out, "BROKEN     POST /orders") {
		t.Errorf("known mistakes of the hand-written sample were missed:\n%s", out)
	}
	for n, d := range good {
		put(t, dir, n, d)
	}

	// Rules that were changed, or a module that isn't allowed, stop everything.
	mod := get(t, dir+"/go.mod")
	put(t, dir, "go.mod", mod+"\nreplace golang.org/x/sys => ./evil\n")
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Try(ctx, &task); err == nil || !strings.Contains(err.Error(), "go.mod") {
		t.Errorf("a changed go.mod: %v", err)
	}
	s.Close()
	put(t, dir, "go.mod", mod)
	facts := filepath.Join(s.dir, "facts.json")
	put(t, s.dir, "facts.json", strings.Replace(get(t, facts), `"status":201`, `"status":200`, 1))
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "were changed") {
		t.Errorf("changed answers: %v", err)
	}
}

func TestJudge(t *testing.T) {
	bad := []compare.Difference{{Path: []string{"body", "x"}, What: "differs"}}
	cases := []Case{{Route: 0}, {Route: 0, Hidden: true}, {Route: 1}, {Route: 1, Hidden: true}}
	r := judge(cases, [][]compare.Difference{nil, bad, bad, nil}, 3)
	if r[0].ok() || len(r[0].Failed) != 0 || r[0].HiddenFailed != 1 || fmt.Sprint(r[0].HiddenIn) != "[body]" {
		t.Errorf("only a hidden request differs: %+v", r[0])
	}
	if r[1].ok() || len(r[1].Failed) != 1 {
		t.Errorf("a visible request differs: %+v", r[1])
	}
	if r[2].ok() {
		t.Error("a route without requests can't match")
	}
}

func TestRecordedValuesStayPrivate(t *testing.T) {
	s := &State{Routes: []*RouteState{{}}}
	b := []byte(`{"email":"ada@example.com","n":[1,2]}`)
	v, _ := compare.Parse(b)
	if got := show(shape(v)); strings.Contains(got, "ada") || !strings.Contains(got, "text of length 15") {
		t.Error(got)
	}
	s.addCases(recorded(t, "../../examples/requests.jsonl"), false)
	hidden := 0
	for _, c := range s.facts.Cases {
		if c.Hidden {
			hidden++
		}
	}
	if hidden != 6 { // 31 requests
		t.Errorf("%d hidden", hidden)
	}
}
