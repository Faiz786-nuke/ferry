package convert

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ferry/internal/convert/sandbox"
	"ferry/internal/convert/target"
	"ferry/internal/convert/trace"
	"ferry/internal/replay"
)

const examples = "../../examples/"

// begin starts a conversion of the orders sample with the correct new code.
func begin(t *testing.T, reqs, made []replay.Request) (*State, []sandbox.File) {
	t.Helper()
	box(t) // skips without Docker
	t.Setenv("FERRY_CONVERT_HOME", t.TempDir())
	dir := filepath.Join(t.TempDir(), "new")
	s, err := Start(ctx, load(t, examples+"orders-node"), dir, reqs, made, "go", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	for _, n := range []string{"main.go", "routes.go", "orders.go"} {
		put(t, dir, n, get(t, examples+"orders-converted/"+n))
	}
	files, err := target.Go.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s, files
}

func change(t *testing.T, files []sandbox.File, name, old, new string) []sandbox.File {
	t.Helper()
	out := append([]sandbox.File(nil), files...)
	for i, f := range out {
		if f.Path == name {
			text := strings.Replace(string(f.Data), old, new, 1)
			if text == string(f.Data) {
				t.Fatalf("the text to change is missing: %s", old)
			}
			out[i].Data = []byte(text)
		}
	}
	return out
}

// Code that gives every right answer can still be wrong. Each check must find
// what it is there for, and say nothing about the correct code.
func TestHardChecks(t *testing.T) {
	s, good := begin(t, recorded(t, examples+"requests.jsonl"), nil)
	racy := change(t, change(t, good, "routes.go", "// routes doesn't", "var hits = map[string]int{}\n\n// routes doesn't"), "routes.go", "p := pathname(r.RequestURI)", "p := pathname(r.RequestURI)\n\t\thits[p]++")
	unsafe := change(t, change(t, good, "orders.go", `"errors"`, "\"crypto/md5\"\n\t\"errors\""), "orders.go", "const maxBody", "var _ = md5.Sum(nil)\n\nconst maxBody")
	hungry := change(t, good, "routes.go", "p := pathname(r.RequestURI)", "p := pathname(r.RequestURI)\n\t\tif p == \"/orders\" {\n\t\t\tb := bytes.Repeat([]byte(p), 40<<20)\n\t\t\ttime.Sleep(200 * time.Millisecond)\n\t\t\tdefer runtime.KeepAlive(b)\n\t\t}")
	hungry = change(t, hungry, "routes.go", "import (", "import (\n\t\"bytes\"\n\t\"runtime\"\n\t\"time\"")
	stubborn := change(t, good, "main.go", "syscall.SIGTERM, syscall.SIGINT", "syscall.SIGHUP")
	fragile := change(t, good, "main.go", "p.IdleDuration > 50*time.Millisecond", "p.IdleDuration > time.Hour")

	var wg sync.WaitGroup
	slots := make(chan struct{}, 3)
	check := func(name string, want string, f func(box *sandbox.Sandbox) (string, error)) {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			got := ""
			err := s.withBox(ctx, func(box *sandbox.Sandbox) (err error) { got, err = f(box); return err })
			if err != nil || want == "" && got != "" || !strings.Contains(got, want) {
				t.Errorf("%s: %v\n got %.600s\nwant %q", name, err, got, want)
			}
		})
	}
	races := func(files []sandbox.File) func(*sandbox.Sandbox) (string, error) {
		return func(box *sandbox.Sandbox) (got string, err error) {
			err = s.races(ctx, box, files, func(f string, a ...any) { got += fmt.Sprintf(f, a...) + "\n" })
			return got, err
		}
	}
	lint := func(files []sandbox.File) func(*sandbox.Sandbox) (string, error) {
		return func(box *sandbox.Sandbox) (string, error) { return target.Go.Lint(ctx, box, files) }
	}
	failure := func(files []sandbox.File) func(*sandbox.Sandbox) (string, error) {
		return func(box *sandbox.Sandbox) (string, error) {
			p, err := s.project(ctx)
			if err != nil {
				return "", err
			}
			pr := &Proof{Routes: make([]RouteProof, len(s.Routes))}
			err = s.speedAndFailure(ctx, box, p, files, pr)
			got := ""
			for _, r := range pr.Routes {
				got += strings.Join(r.Reasons, "\n")
			}
			if pr.Old.PerSecond == 0 || pr.New.PerSecond == 0 || pr.New.Memory == 0 || pr.New.Failed > 0 {
				got += fmt.Sprintf("no speed: %+v %+v", pr.Old, pr.New)
			}
			return got, err
		}
	}
	check("correct code, races", "", races(good))
	check("shared data without a lock", "routes.go:", races(racy))
	check("needs too much memory", "used too much memory", races(hungry))
	check("ignores SIGTERM", "SIGTERM", races(stubborn))
	check("correct code, lint", "", lint(good))
	check("weak cryptography", "gosec", lint(unsafe))
	check("correct code, vulnerabilities", "", func(box *sandbox.Sandbox) (string, error) { return target.Go.Vulnerable(ctx, box, good) })
	check("correct code, database failure", "", failure(good))
	check("dead connections after a restart", "after the database comes back", failure(fragile))
	wg.Wait()
}

// With few requests, wrong code would pass. That must not count as proven.
func TestTooFewRequests(t *testing.T) {
	made := []replay.Request{
		{Method: "POST", Path: "/orders", Header: map[string]string{"Content-Type": "application/json"}, Body: []byte(`{"customer":"eve","item":"lamp","quantity":1,"price":"1.50"}`)},
		{Method: "GET", Path: "/orders/{{1.body.id}}"},
	}
	s, files := begin(t, nil, made)
	pr := &Proof{Routes: make([]RouteProof, len(s.Routes))}
	s.fromRecords(pr)
	if err := s.withBox(ctx, func(box *sandbox.Sandbox) error { return s.compareAll(ctx, box, files, pr) }); err != nil {
		t.Fatal(err)
	}
	if err := s.mistakes(ctx, files, pr, t.Logf); err != nil {
		t.Fatal(err)
	}
	for i, r := range s.Routes {
		p := pr.Routes[i]
		t.Logf("%s: %d of %d noticed, %q", r.name(), p.Noticed, p.Tried, p.Reasons)
		if pr.Proven(i) {
			t.Errorf("%s counts as proven", r.name())
		}
	}
	if p := pr.Routes[1]; p.Tried < 20 || p.Noticed == 0 || p.Noticed == p.Tried || !strings.Contains(strings.Join(p.Reasons, " "), "add more requests") {
		t.Errorf("POST /orders: %+v", p)
	}

	// The files for the user: a valid migration, and no route moves unproven.
	spec, _ := s.migration(pr)
	if !spec.UnlistedStayOnOld || len(spec.Routes) != len(s.Routes)-1 {
		t.Errorf("%+v", spec)
	}
	for _, r := range spec.Routes {
		if !r.StayOnOld {
			t.Errorf("%s %s would move without a proof", r.Method, r.Path)
		}
	}
	for i := range pr.Routes {
		pr.Routes[i].Reasons = nil
	}
	pr.Whole = nil
	spec, _ = s.migration(pr)
	if err := spec.Validate(); err != nil || spec.PartlyMoved() || !spec.Routes[3].ReadOnly || strings.Join(spec.Routes[3].FormFields, " ") != "created_at updated_at" {
		t.Errorf("%v %+v", err, spec.Routes)
	}
	md := string(s.markdown(pr, nil, 0))
	if !strings.Contains(md, "6 proven, 0 not proven") {
		t.Errorf("%.600s", md)
	}
	s.Proof = pr
	pr.Code = "of other code"
	if s.proof() != nil {
		t.Error("a proof for other code was used")
	}
}

func TestDatabaseFailure(t *testing.T) {
	ok, bad, none := trace.Step{Status: 200}, trace.Step{Status: 500}, trace.Step{Failed: true}
	for _, c := range []struct {
		name       string
		stopped    bool
		down, back [2]trace.Step
		want       int
	}{
		{"same", false, [2]trace.Step{bad, bad}, [2]trace.Step{ok, ok}, 0},
		{"hides the error", false, [2]trace.Step{bad, ok}, [2]trace.Step{ok, ok}, 1},
		{"doesn't recover", false, [2]trace.Step{bad, bad}, [2]trace.Step{ok, bad}, 1},
		{"old one crashed", true, [2]trace.Step{none, bad}, [2]trace.Step{none, ok}, 0},
		{"both crashed", true, [2]trace.Step{none, none}, [2]trace.Step{none, none}, 2},
		{"old one crashed, new one doesn't recover", true, [2]trace.Step{none, bad}, [2]trace.Step{none, bad}, 1},
	} {
		if got := failure(c.stopped, c.down, c.back, trace.Volatile{}); len(got) != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// A skipped route always answers differently. That must not count as noticing a
// deliberate mistake somewhere else.
func TestSkippedRoutesNoticeNothing(t *testing.T) {
	old := trace.Trace{Steps: []trace.Step{{Status: 200, Body: []byte("a")}, {Status: 200, Body: []byte("b")}}}
	s := &State{Routes: []*RouteState{{Skipped: "a reason"}, {}}}
	s.facts.Trace, s.facts.Volatile = old, make([]trace.Volatile, 2)
	s.facts.Cases = []Case{{Route: 0}, {Route: 1}}
	skipped := trace.Trace{Steps: []trace.Step{{Status: 404}, old.Steps[1]}}
	mistake := trace.Trace{Steps: []trace.Step{{Status: 404}, {Status: 200, Body: []byte("c")}}}
	for name, c := range map[string]struct {
		tr   trace.Trace
		want bool
	}{"only the skipped route differs": {skipped, false}, "a real mistake": {mistake, true}} {
		if got, err := s.differs(c.tr, map[int]bool{0: true}); err != nil || got != c.want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if s.matters([]int{0}) || !s.matters([]int{0, 1}) {
		t.Error("changes that only a skipped route reaches should be left out")
	}
}

func TestSlowerIsSaid(t *testing.T) {
	old := Speed{PerSecond: 20000, P95: 1200 * time.Microsecond}
	for _, c := range []struct {
		now  Speed
		want bool
	}{{Speed{PerSecond: 6700, P95: 2600 * time.Microsecond}, true}, {Speed{PerSecond: 19000, P95: 2600 * time.Microsecond}, true}, {Speed{PerSecond: 17000, P95: 1400 * time.Microsecond}, false}} {
		if got := (&Proof{Old: old, New: c.now}).slower(); (got != "") != c.want {
			t.Errorf("%+v: %q", c.now, got)
		}
	}
}
