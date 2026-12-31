package convert

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ferry/internal/convert/nodejs"
	"ferry/internal/convert/sandbox"
	"ferry/internal/convert/target"
	"ferry/internal/convert/trace"
	"ferry/internal/replay"
	"ferry/internal/testpg"
)

var ctx = context.Background()

func load(t *testing.T, dir string) *Project {
	t.Helper()
	p, err := Load(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func box(t *testing.T) *sandbox.Sandbox {
	t.Helper()
	if exec.Command("docker", "info").Run() != nil {
		if os.Getenv("FERRY_TEST_REQUIRED") != "" {
			t.Fatal("docker isn't running")
		}
		t.Skip("docker isn't running")
	}
	s, err := sandbox.Open(ctx, append(target.Go.Images(), target.Rust.Images()...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func recorded(t *testing.T, file string) (out []replay.Request) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for sc := bufio.NewScanner(bytes.NewReader(b)); sc.Scan(); {
		var q replay.Request
		if err := json.Unmarshal(sc.Bytes(), &q); err != nil {
			t.Fatal(err)
		}
		out = append(out, q)
	}
	return out
}

// The sample must be understood without any hint about it.
func TestOrdersBaseline(t *testing.T) {
	t.Parallel()
	p := load(t, "../../examples/orders-node")
	p.Schema, _ = os.ReadFile("../../examples/schema.sql")
	o, err := Install(ctx, box(t), p)
	if err != nil {
		t.Fatal(err)
	}
	reqs := recorded(t, "../../examples/requests.jsonl")
	cov, _, err := o.Reached(ctx, reqs)
	if err != nil {
		t.Fatal(err)
	}
	gaps := cov.Gaps()
	var got []string
	for _, g := range gaps {
		got = append(got, fmt.Sprintf("%d %.20s", g.Line, g.Code))
	}
	if want := []string{"6 () => {}", "23 throw new Error(\"too", "34 return send(res, 200", "63 catch (e) { console.", "69 ?? 3000", "70 () => server.close(("}; len(got) != len(want) {
		t.Errorf("unreached code: %q", got)
	} else {
		for i := range want {
			if !strings.HasPrefix(want[i], got[i]) && !strings.HasPrefix(got[i], want[i]) {
				t.Errorf("unreached code: %q, want %q", got[i], want[i])
			}
		}
	}
	for _, g := range gaps {
		if g.Line == 23 {
			for _, i := range g.Next {
				if m := reqs[i].Method; m != "POST" && m != "PATCH" {
					t.Errorf("a %s request is said to lead to the body limit", m)
				}
			}
			if len(g.Next) == 0 {
				t.Error("no request is said to lead to the body limit")
			}
		}
	}

	tr, vol, err := o.Baseline(ctx, reqs)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]bool{}
	for i, v := range vol {
		if len(v.Unstable) > 0 {
			t.Errorf("request %d can't be compared: %v", i+1, v.Unstable)
		}
		for _, f := range v.Form {
			fields[f[len(f)-1]] = true
		}
	}
	if len(fields) != 2 || !fields["created_at"] || !fields["updated_at"] {
		t.Errorf("fields that change by themselves: %v", fields)
	}
	if len(tr.Steps) != len(reqs) || tr.Steps[0].Failed {
		t.Errorf("%d answers", len(tr.Steps))
	}
}

func TestExpressRoutes(t *testing.T) {
	t.Parallel()
	want := []string{"GET /a", "GET /admin/stats", "* /any", "GET /api/v1/users/:user/items", "DELETE /api/v1/users/:user/items/:id",
		"GET /api/v1/users/:user/items/:id", "GET /b", "GET /health", "GET /things", "POST /things", `GET /^\/re\d+$/`}
	for _, v := range []string{"4", "5"} {
		t.Run(v, func(t *testing.T) {
			t.Parallel()
			o, err := Install(ctx, box(t), load(t, "testdata/express"+v))
			if err != nil {
				t.Fatal(err)
			}
			version, routes, err := o.Routes(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range routes {
				got = append(got, r.String())
			}
			slices.Sort(got)
			w := slices.Sorted(slices.Values(want))
			if !strings.HasPrefix(version, "Express "+v+".") || !slices.Equal(got, w) {
				t.Errorf("%s\ngot  %q\nwant %q", version, got, w)
			}
		})
	}
}

// Fastify says itself which route it chose, so its answers are compared with
// Ferry's rules.
func TestFastifyRoutes(t *testing.T) {
	t.Parallel()
	want := []string{"DELETE /api/v1/more/deep", "GET /", "GET /a::b", "GET /api/v1", "GET /api/v1/items/:id", "GET /files/*", "GET /files/:name.json", "GET /maybe/:x?",
		"GET /near/:lat-:lng", "GET /users/:id", "GET /users/:id/posts/:post", "GET /users/me", "GET /users/me/*", `GET /years/:year(^\d{4}$)`, "GET /years/:other", "PATCH /users/:id", "POST /users", "PUT /users/:id"}
	for _, v := range []string{"4", "5", "4 loose", "5 loose"} {
		t.Run(v, func(t *testing.T) {
			t.Parallel()
			v, loose, _ := strings.Cut(v, " ")
			p := load(t, "testdata/fastify"+v)
			p.Config.Env = map[string]string{"LOOSE": loose}
			o, err := Install(ctx, box(t), p)
			if err != nil {
				t.Fatal(err)
			}
			err = o.With(ctx, true, func(s *sandbox.Service, _ *sandbox.Database) error {
				framework, routes, err := nodejs.Routes(s.URL)
				if err != nil {
					return err
				}
				var got []string
				for _, r := range routes {
					got = append(got, r.String())
				}
				slices.Sort(got)
				if w := slices.Sorted(slices.Values(want)); !strings.HasPrefix(framework, "Fastify "+v+".") || !slices.Equal(got, w) {
					t.Errorf("%s\ngot  %q\nwant %q", framework, got, w)
				}
				m := nodejs.NewMatcher(routes)
				for _, q := range strings.Fields(`GET/ GET/?a=/users/1 GET/users/7 GET/users/me GET/users/men GET/users/ GET/users GET/Users/7 GET/users/7/ GET/users/me/ GET/users/me/x/y
					GET/users/me/posts/1 GET/users/7/posts/1 GET/users/7/posts GET/files/ GET/files GET/files/a/b.c GET/files/x.json GET/files/x.jsonp GET/files/a/x.json GET/years/2026 GET/years/20261
					GET/years/x GET/near/1-2 GET/near/1-2-3 GET/near/12 GET/maybe GET/maybe/ GET/maybe/1 GET/maybe/1/2 GET/a:b GET/a::b HEAD/users/7 HEAD/users POST/users POST/users/7
					PUT/users/7 PATCH/users/me DELETE/users/7 GET/api/v1 GET/api/v1/ HEAD/api/v1/ GET/api/v1/items/3 GET/api/v1/items/3/ GET/api/v1/items DELETE/api/v1/more/deep DELETE/api/v1/more GET//users/7 GET//users//7// GET/%75sers/7 GET/users%2F7 GET/users/%6de GET/users/a%2Fb GET/API/V1/ITEMS/3/`) {
					method, path, _ := strings.Cut(q, "/")
					r, err := http.NewRequestWithContext(ctx, method, s.URL+"/"+path, nil)
					if err != nil {
						return err
					}
					res, err := http.DefaultClient.Do(r)
					if err != nil {
						return err
					}
					var a struct{ Route string }
					_ = json.NewDecoder(res.Body).Decode(&a) // a HEAD answer has no body
					_ = res.Body.Close()
					mine, found := "", m.Find(method, "/"+path)
					if found >= 0 {
						mine = routes[found].Path
					}
					theirs := a.Route
					if method == "HEAD" {
						if (res.StatusCode != 404) != (found >= 0) {
							t.Errorf("%s: Fastify answers %d, Ferry says %q", q, res.StatusCode, mine)
						}
						continue
					}
					if v == "4" && q == "GET/files/" {
						continue // Fastify 4 takes the empty name for /files/:name.json, by mistake
					}
					if strings.TrimSuffix(mine, "/") != strings.TrimSuffix(theirs, "/") && strings.TrimSuffix(mine, "?") != theirs {
						t.Errorf("%s: Fastify chose %q, Ferry says %q", q, theirs, mine)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNestRoutes(t *testing.T) {
	t.Parallel()
	want := []string{"DELETE /api/cats/:id/toys/:toy", "GET /api/cats", "GET /api/cats/:id", "GET /health", "POST /api/cats"}
	for _, v := range []string{"11", "12"} {
		for _, server := range []string{"Express", "Fastify"} {
			t.Run(v+server, func(t *testing.T) {
				t.Parallel()
				p := load(t, "testdata/nest"+v)
				p.Config.Env = map[string]string{"ADAPTER": strings.ToLower(server)}
				o, err := Install(ctx, box(t), p)
				if err != nil {
					t.Fatal(err)
				}
				framework, routes, err := o.Routes(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, r := range routes {
					got = append(got, r.String())
				}
				slices.Sort(got)
				if !strings.HasPrefix(framework, server+" ") || strings.Contains(framework, "and") || !slices.Equal(got, want) {
					t.Errorf("%s\ngot  %q\nwant %q", framework, got, want)
				}
			})
		}
	}
}

func TestSchemaFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, data := range map[string]string{"package.json": `{"main":"a.js"}`, "package-lock.json": `{}`, "a.js": "",
		"m/2_b/migration.sql": "two", "m/1_a/migration.sql": "one", "m/1_a/down.sql": "never", "m/lock.toml": "never", "seed.sql": "three", ConfigFile: `{"schema":["m","seed.sql"]}`} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := string(load(t, dir).Schema); got != "one\ntwo\nthree\n" {
		t.Errorf("schema %q", got)
	}
}

// SQL from recorded requests can hold their values.
func TestWithoutValues(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`select "a1" from t2 where x = $1 limit $12`: `select "a1" from t2 where x = $1 limit $12`,
		`where name = 'O''Neil' and n = 42.5`:        `where name = ? and n = ?`,
		"insert into t values (7,-8,$tag$it's$tag$)": "insert into t values (?,-?,?)",
	} {
		if got := withoutValues(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestSecretsStayOut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	key := "ghp_" + "x7Kq2LmN9pRs4TvW" + "8yZa3BcD6eFg1HjU5nQo" // not a real token
	for name, data := range map[string]string{
		"package.json": `{"scripts":{"start":"node a.js"},"dependencies":{"pg":"8","ws":"8","axios":"1"}}`, "package-lock.json": `{"packages":{"node_modules/bcrypt":{"hasInstallScript":true}}}`,
		"a.js": "// one\nfetch('x')\n", ".env": "K=" + key, ".env.example": "K=", "config/prod.pem": "x", "notes/private.txt": "x", "big.log": "x",
		".ferryignore": "# private\nnotes/\n*.log\n", "src/keys.js": "module.exports = { token: '" + key + "' }", "node_modules/x/i.js": "x",
	} {
		f := dir + "/" + name
		if err := os.MkdirAll(f[:strings.LastIndex(f, "/")], 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/passwd", dir+"/link.js"); err != nil {
		t.Fatal(err)
	}
	p := load(t, dir)
	var in, out []string
	for _, f := range p.Files {
		in = append(in, f.Path)
	}
	for _, n := range p.KeptOut {
		out = append(out, n.Where)
	}
	slices.Sort(in)
	slices.Sort(out)
	if got, want := strings.Join(in, " "), ".env.example .ferryignore a.js package-lock.json package.json src/keys.js"; got != want {
		t.Errorf("copied: %s", got)
	}
	if got, want := strings.Join(out, " "), ".env big.log config/prod.pem link.js notes/private.txt"; got != want {
		t.Errorf("kept out: %s", got)
	}
	stop, attend := p.Look()
	if s := fmt.Sprint(stop); !strings.Contains(s, "ws") || len(stop) != 1 {
		t.Errorf("can't be converted: %s", s)
	}
	if s := fmt.Sprint(attend); !strings.Contains(s, "axios") || !strings.Contains(s, "bcrypt") || !strings.Contains(s, "a.js:2") {
		t.Errorf("needs attention: %s", s)
	}
	leaks, err := Leaks(ctx, box(t), p)
	if err != nil {
		t.Fatal(err)
	}
	if s := fmt.Sprint(leaks); len(leaks) != 1 || !strings.Contains(s, "src/keys.js:1") || strings.Contains(s, key) {
		t.Errorf("secrets in files: %s", s)
	}
}

// The converted samples pass the tests that Ferry wrote for them.
func TestGeneratedTests(t *testing.T) {
	for _, name := range []string{"orders", "shop", "traps", "links", "tickets", "library"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := testpg.Old.Create(t)
			c := exec.Command("go", "test", "-count=1", "./...")
			c.Dir = examples + name + "-converted"
			c.Env = append(os.Environ(), "TEST_DATABASE_URL="+d.DSN)
			for k, v := range load(t, examples+name+"-node").Config.Env {
				c.Env = append(c.Env, k+"="+v)
			}
			if out, err := c.CombinedOutput(); err != nil || !strings.Contains(string(out), "ok ") {
				t.Fatalf("%v\n%.3000s", err, out)
			}
		})
	}
}

// While the database is down, the report says what differs, but shows no values.
func TestFailureNamesThePart(t *testing.T) {
	step := func(message string) trace.Step {
		return trace.Step{Status: 500, Header: map[string]string{"Content-Type": "application/json"}, Body: []byte(`{"message":"` + message + `"}`)}
	}
	same := [2]trace.Step{step("a"), step("a")}
	if why := failure(false, same, same, trace.Volatile{}); len(why) > 0 {
		t.Errorf("equal answers: %q", why)
	}
	why := strings.Join(failure(false, [2]trace.Step{step("private-1"), step("private-2")}, same, trace.Volatile{}), "\n")
	if !strings.Contains(why, "both answer 500, but body.message differs") || strings.Contains(why, "private") {
		t.Errorf("got %q", why)
	}
}

// A reason that turns out wrong can be replaced without recording again.
func TestAcceptReplacesTheReason(t *testing.T) {
	t.Setenv("FERRY_CONVERT_HOME", t.TempDir())
	s := &State{dir: t.TempDir(), Accepted: []Accepted{{File: "a.js", Line: 3, Code: "x()", Reason: "first"}}}
	if err := s.Accept("a.js:3", "better"); err != nil || len(s.Accepted) != 1 || s.Accepted[0].Reason != "better" {
		t.Errorf("got %v, %+v", err, s.Accepted)
	}
	if err := s.Accept("a.js:4", "other"); err == nil {
		t.Error("a place without a gap was accepted")
	}
}

// The delivered tests send the same addresses as Ferry did.
func TestAsSent(t *testing.T) {
	for in, want := range map[string]string{
		`/x\..\orders/1`:                       "/x%5C..%5Corders/1",
		"///x/orders/1":                        "///x/orders/1",
		"/orders/1#x":                          "/orders/1",
		"/orders/%31?a=%zz&b[]=<":              "/orders/%31?a=%zz&b[]=<",
		"/a/{{12.body.id}}/é?t={{1.body.a.b}}": "/a/{{12.body.id}}/%C3%A9?t={{1.body.a.b}}",
		"/%zz":                                 "/%zz",
	} {
		if got := asSent(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
