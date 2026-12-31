package convert

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"ferry/internal/convert/sandbox"
	"ferry/internal/convert/target"
	"ferry/internal/testpg"
)

const rustRoutes = `use std::sync::Arc;

use axum::{Router, extract::Request, http::StatusCode, response::{IntoResponse, Response}};
use serde_json::json;

use crate::App;

pub fn routes(app: Arc<App>) -> Router {
    Router::new().fallback(all).with_state(app)
}

fn small(n: usize, l: &[usize]) -> bool {
    n < 7 && l.iter().any(|x| x + 1 == n + 1)
}

async fn all(request: Request) -> Response {
    let path = request.uri().path();
    let mut n = path.len();
    n += 1;
    if let Some(rest) = path.strip_prefix("/x/") {
        n = rest.len();
    }
    n = match path.strip_prefix("/y/") {
        Some(rest) => rest.len(),
        None => n, // not a name that takes everything
    };
    let text = match path {
        "/first" => "ONE",
        _ => "other",
    };
    (StatusCode::OK, json!({"text": text, "n": n, "small": small(n, &[1, 2, 3])}).to_string()).into_response()
}
`

func rustService(t *testing.T, routes string) []sandbox.File {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "new")
	if err := target.Rust.Skeleton(dir, "DATABASE_URL"); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "src/routes.rs", routes)
	files, err := target.Rust.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func answer(t *testing.T, b *sandbox.Sandbox, built *target.Built, change, path string) string {
	t.Helper()
	v, err := built.Start(ctx, b, map[string]string{"FERRY_CHANGE": change}, "DATABASE_URL", "")
	if err != nil {
		t.Fatal(err)
	}
	defer v.Stop()
	r, err := http.Get(v.URL + path) //nolint:noctx // a local test
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	text, _ := io.ReadAll(r.Body)
	return string(text)
}

// Every file in the sandbox has the same date, and cargo goes by dates. An old
// program that is taken for the new one would make all other checks worthless.
func TestRustBuildsTheNewestSource(t *testing.T) {
	b := box(t)
	one := rustService(t, rustRoutes)
	two := rustService(t, strings.Replace(rustRoutes, `"ONE"`, `"TWO"`, 1))
	changed, err := target.Rust.BuildChanged(ctx, b, one)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		files []sandbox.File
		want  string
	}{{one, "ONE"}, {two, "TWO"}, {one, "ONE"}} {
		built, err := target.Rust.Build(ctx, b, x.files)
		if err != nil {
			t.Fatal(err)
		}
		if got := answer(t, b, built, "", "/first"); !strings.Contains(got, x.want) {
			t.Errorf("got %s, want %s", got, x.want)
		}
	}

	// Each kind of change must be there, and do something.
	if len(changed.Refused) > 0 {
		t.Errorf("the compiler refused %v", changed.Refused)
	}
	id := map[string]string{}
	for _, c := range changed.Changes {
		id[c.What] = strconv.Itoa(c.ID)
	}
	const first = `{"text":"ONE","n":7,"small":false}`
	for _, x := range []struct{ what, path, got string }{
		{"<= in place of <: n < 7", "/first", first}, // 7 isn't in the list
		{"leave out the condition: n < 7", "/first", first},
		{"leave out the condition: l.iter().any(|x| x + 1 == n + 1)", "/1234", ""},
		{"turn the condition around: x + 1 == n + 1", "/1234", ""},
		{"skip the branch: let Some(rest) = path.strip_prefix(\"/x/\")", "/x/a", ""},
		{"leave out: n += 1;", "/first", ""},
		{"leave out the case: \"/first\"", "/first", ""},
		{"one more than 3", "/x/abc", ""},
		{"another text than \"ONE\"", "/first", ""},
		{"another text than \"n\"", "/first", ""},
	} {
		if id[x.what] == "" {
			t.Errorf("no change %q in %v", x.what, changed.Changes)
			continue
		}
		without, with := answer(t, b, changed.Built, "", x.path), answer(t, b, changed.Built, id[x.what], x.path)
		if x.got != "" && with != x.got || x.got == "" && with == without {
			t.Errorf("%s: got %s, without it %s", x.what, with, without)
		}
	}
	if got := answer(t, b, changed.Built, "0", "/__ferry/reached"); !strings.HasPrefix(got, "[") {
		t.Errorf("which changes were reached: %s", got)
	}
}

// Ferry's own code must pass its own checks, and each check must find what it is
// there for.
func TestRustChecks(t *testing.T) {
	b := box(t)
	good := rustService(t, rustRoutes)
	for _, x := range []struct{ name, old, new, want string }{
		{"correct code", "", "", ""},
		{"can panic", `let mut n = path.len();`, `let mut n: usize = path.parse().unwrap();`, "unwrap"},
		{"can stop the service", `n += 1;`, `if n == 99 { std::process::exit(1) }`, "exit"},
		{"unused", `n += 1;`, `n += 1; let unused = 1;`, "unused"},
		{"its own macro", `fn small(`, "macro_rules! hide { () => { 1 } }\n\nfn small(", "macro_rules!"},
		{"unsafe", `n += 1;`, `n += unsafe { *(&1_usize as *const usize) };`, "unsafe"},
	} {
		files := good
		if x.old != "" {
			files = change(t, good, "src/routes.rs", x.old, x.new)
		}
		got, err := target.Rust.Lint(ctx, b, files)
		if err != nil || x.want == "" && got != "" || !strings.Contains(got, x.want) {
			t.Errorf("%s: %v\n got %.900s\nwant %q", x.name, err, got, x.want)
		}
	}
	if got, err := target.Rust.Vulnerable(ctx, b, good); err != nil || got != "" {
		t.Errorf("vulnerable packages: %v\n%s", err, got)
	}
	_, err := target.Rust.Build(ctx, b, change(t, good, "src/routes.rs", "n += 1;", "n += path;"))
	if err == nil || !strings.Contains(err.Error(), "src/routes.rs:") {
		t.Errorf("code that doesn't build: %v", err)
	}
	built, err := target.Rust.BuiltSQL(ctx, b, change(t, good, "src/routes.rs", "async fn all(",
		"const FIXED: &str = \"SELECT 1\";\n\npub async fn ask(c: &tokio_postgres::Client, name: &str) {\n    let _ = crate::db::query(c, FIXED, &[]).await;\n    let _ = crate::db::query(c, &format!(\"SELECT {name}\"), &[]).await;\n}\n\nasync fn all("))
	if err != nil || len(built) != 1 || !strings.HasPrefix(built[0], "src/routes.rs:") {
		t.Errorf("SQL from parts: %v %v", built, err)
	}
}

// The files that decide what is downloaded and run must be Ferry's own.
func TestRustFilesStayFerrys(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new")
	if err := target.Rust.Skeleton(dir, "DATABASE_URL"); err != nil {
		t.Fatal(err)
	}
	read := func() error { _, err := target.Rust.Read(dir); return err }
	if err := read(); err != nil {
		t.Fatal(err)
	}
	edit := func(name, old, new string) (undo func()) {
		p := filepath.Join(dir, name)
		before, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(before), old) {
			t.Fatal(name, old, err)
		}
		put(t, dir, name, strings.Replace(string(before), old, new, 1))
		return func() { put(t, dir, name, string(before)) }
	}
	undo := edit("src/main.rs", "POOL_SIZE: usize = 10", "POOL_SIZE: usize = 25")
	if err := read(); err != nil {
		t.Errorf("another pool size: %v", err)
	}
	undo()
	for _, x := range [][3]string{
		{"Cargo.toml", `base64 = "0.23"`, "base64 = { git = \"https://example.com/x\" }"},
		{"Cargo.toml", "forbid", "allow"},
		{"Cargo.lock", "checksum", "checksun"},
		{"src/main.rs", "from_secs(95)", "from_secs(96)"},
		{"src/db.rs", "Type::UNKNOWN", "Type::TEXT"},
		{"src/js.rs", "DEEPEST: usize = 1000", "DEEPEST: usize = 9000"},
	} {
		undo := edit(x[0], x[1], x[2])
		if read() == nil {
			t.Errorf("%s can be changed", x[0])
		}
		undo()
	}
	for _, n := range []string{"build.rs", ".cargo/config.toml", "rust-toolchain.toml", "clippy.toml"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, n)), 0o755); err != nil {
			t.Fatal(err)
		}
		put(t, dir, n, "x")
		if read() == nil {
			t.Errorf("%s is accepted", n)
		}
		if err := os.RemoveAll(filepath.Join(dir, strings.Split(n, "/")[0])); err != nil {
			t.Fatal(err)
		}
	}
}

// What the compiler refuses was never tried. If that is most of it, the rest
// says too little.
func TestRefusedCounts(t *testing.T) {
	s := &State{Routes: []*RouteState{{}, {}, {Skipped: "a reason"}}}
	s.facts.Cases = []Case{{Route: 0}, {Route: 1}, {Route: 2}}
	at := func(id, line int) target.Change { return target.Change{ID: id, File: "a.rs", Line: line} }
	changes := []target.Change{at(1, 10), at(2, 11), at(3, 50), at(4, 90), at(5, 12)}
	reachedBy := map[int][]int{1: {0}, 2: {0}, 3: {1}, 4: {2}} // no request reaches 5
	refused := []target.Change{at(6, 12), at(7, 13), at(8, 49), at(9, 51), at(10, 91), at(11, 92)}
	pr := &Proof{Routes: make([]RouteProof, 3)}
	s.countRefused(pr, changes, refused, reachedBy)
	if pr.Refused != 6 || len(pr.Routes[0].Reasons) != 0 || len(pr.Routes[2].Reasons) != 0 {
		t.Errorf("half refused is still enough, and skipped routes don't count: %+v", pr)
	}
	if r := pr.Routes[1].Reasons; len(r) != 1 || !strings.Contains(r[0], "refused 2 of its 3") {
		t.Errorf("most refused: %q", r)
	}
}

// The samples have copies of Ferry's files, and must stay free of findings.
// After a change to Ferry's files, copy them there and prove the samples again.
func TestRustSamples(t *testing.T) {
	b := box(t)
	for _, n := range []string{"orders", "shop", "traps"} {
		files, err := target.Rust.Read(examples + n + "-rust")
		if err != nil {
			t.Errorf("%s: %v", n, err)
			continue
		}
		if got, err := target.Rust.Lint(ctx, b, files); err != nil || got != "" {
			t.Errorf("%s: %v\n%.900s", n, err, got)
		}
	}
}

// The judge must accept the correct Rust service, and explain every mistake and
// everything harmful.
func TestRustLoop(t *testing.T) {
	box(t) // skips without Docker
	t.Setenv("FERRY_CONVERT_HOME", t.TempDir())
	dir := filepath.Join(t.TempDir(), "new")
	made, err := ReadRequests(strings.NewReader(get(t, examples+"requests-edge.jsonl")))
	if err != nil {
		t.Fatal(err)
	}
	first, err := Start(ctx, load(t, examples+"orders-node"), dir, recorded(t, examples+"requests.jsonl"), made, "rust", false)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	first.facts.Gaps = nil
	var task bytes.Buffer
	if !first.Next(&task) || !strings.Contains(task.String(), "write POST /orders in Rust") || !strings.Contains(task.String(), "src/routes.rs") {
		t.Fatalf("the task is wrong:\n%s", task.String())
	}
	const routes, orders = "src/routes.rs", "src/routes/orders.rs"
	good := map[string]string{}
	for _, n := range []string{"src/main.rs", routes, orders} {
		good[n] = get(t, examples+"orders-rust/"+n)
	}
	try := func(file, old, new string) (bool, string) {
		t.Helper()
		v := *first
		v.dir, v.New, v.Routes = t.TempDir(), t.TempDir(), nil
		for _, r := range first.Routes {
			r2 := *r
			v.Routes = append(v.Routes, &r2)
		}
		if err := os.CopyFS(v.New, os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(v.New, "src/routes"), 0o755); err != nil {
			t.Fatal(err)
		}
		for n, d := range good {
			if n == file {
				if !strings.Contains(d, old) {
					t.Fatalf("the text to change is missing: %s", old)
				}
				d = strings.Replace(d, old, new, 1)
			}
			put(t, v.New, n, d)
		}
		var b bytes.Buffer
		done, err := v.Try(ctx, &b)
		if err != nil {
			t.Fatal(err)
		}
		return done, b.String()
	}
	if done, out := try("", "", ""); !done || strings.Count(out, "same ") != 6 {
		t.Fatalf("the correct service was refused:\n%s", out)
	}
	for _, r := range first.Routes {
		r.Written = true // from now on, a difference is a step back
	}
	for name, c := range map[string]struct{ file, old, new, want string }{
		"length in characters":     {orders, "js::units(s)", "s.chars().count()", "POST /orders"},
		"row not updated":          {orders, "status = $2, updated_at = now()", "status = $2", "updated_at should be a new value"},
		"wrong order of the list":  {orders, "ORDER BY id DESC", "ORDER BY id", "GET /orders"},
		"doesn't build":            {orders, "const MAX_BODY: usize = 65536;", "const MAX_BODY: usize = \"no\";", "src/routes/orders.rs:"},
		"panics":                   {orders, "    let customer = first(search", "    assert!(!search.contains('+'), \"no plus\");\n    let customer = first(search", "500"},
		"ends the whole service":   {routes, "    let method = request.method().clone();", "    let method = request.method().clone();\n    if path == \"/orders\" && method == Method::GET {\n        std::process::exit(3);\n    }", "GET /orders"},
		"ends at once":             {routes, "    Router::new()", "    std::process::exit(3);\n    #[allow(unreachable_code)]\n    Router::new()", "ended right away"},
		"sends data somewhere":     {orders, "    let customer = first(search", "    if std::net::TcpStream::connect((\"1.1.1.1\", 443)).is_ok() {\n        return problem(StatusCode::OK, \"sent\");\n    }\n    let customer = first(search", ""},
		"writes outside its place": {routes, "    Router::new()", "    if std::fs::write(\"/out/service\", b\"other\").is_ok() || std::fs::write(\"/etc/x\", b\"\").is_ok() {\n        std::process::exit(4);\n    }\n    Router::new()", ""},
	} {
		done, out := try(c.file, c.old, c.new)
		if done != (c.want == "") || !strings.Contains(out, c.want) {
			t.Errorf("%s: %v, want %q\n%.1500s", name, done, c.want, out)
		}
	}
}

// The tests that come with the Rust samples pass against a real database.
func TestGeneratedRustTests(t *testing.T) {
	box(t) // skips without Docker
	args := []string{"run", "--rm", "-i", "--network", "ferry-test_default", "--memory", "4g",
		"-v", "ferry-convert-cache-cargo:/cargo:ro", "-e", "CARGO_HOME=/cargo", "-e", "CARGO_TARGET_DIR=/target"}
	run := "set -e; mkdir /src; tar -xmf - -C /src"
	// The samples share the folder for builds, so each forgets the one before.
	pack := []string{"-C", examples, "--exclude", "target", "-cf", "-"}
	for _, n := range []string{"orders", "shop", "traps"} {
		run += fmt.Sprintf("\ncd /src/%s-rust; cargo clean --quiet --locked --offline -p service; TEST_DATABASE_URL='%s' cargo test --quiet --locked --offline", n, testpg.Old.Create(t).Internal)
		for k, v := range load(t, examples+n+"-node").Config.Env {
			args = append(args, "-e", k+"="+v)
		}
		pack = append(pack, n+"-rust")
	}
	tar := exec.Command("tar", pack...)
	tar.Env = append(os.Environ(), "COPYFILE_DISABLE=1")
	src, err := tar.Output()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command("docker", append(args, sandbox.RustImage, "sh", "-c", run)...)
	c.Stdin = bytes.NewReader(src)
	out, err := c.CombinedOutput()
	if err != nil || strings.Contains(string(out), "skipped:") || strings.Count(string(out), "test result: ok.") != 6 {
		t.Fatalf("%v\n%s", err, out[max(0, len(out)-3000):])
	}
	t.Logf("%s", out)
}
