package target

import (
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"ferry/internal/convert/sandbox"
)

//go:embed rust
var rustFiles embed.FS

func rustFile(name string) string {
	b, err := fs.ReadFile(rustFiles, "rust/"+name)
	if err != nil {
		panic(err) // it is part of this program
	}
	return string(b)
}

type rust struct{}

func (rust) Name() string     { return "Rust" }
func (rust) Images() []string { return []string{sandbox.RustImage} }
func (rust) Routes() string   { return "src/routes.rs" }

func (rust) Rules() string {
	var l []string
	for _, m := range regexp.MustCompile(`(?m)^([\w-]+) = `).FindAllStringSubmatch(rustSection("dependencies"), -1) {
		l = append(l, m[1])
	}
	return "- Only these packages: the standard library, " + strings.Join(l, ", ") + `
- Don't change Cargo.toml, Cargo.lock, src/db.rs, src/js.rs, or src/main.rs except POOL_SIZE
- More files go into src/routes/, as modules of src/routes.rs
- No unsafe code, no macro_rules!, no unwrap, expect or panic!
- Query with db::query: it sends values as text, like the pg package
- js.rs has JSON.parse, numbers, trim, parseInt and more as JavaScript does them
- crate::setting("NAME") reads a setting that the old service needs to start. Call it in routes()`
}

func rustSection(name string) string {
	_, s, _ := strings.Cut(rustFile("skeleton/Cargo.toml"), "\n["+name+"]\n")
	s, _, _ = strings.Cut(s, "\n[")
	return s
}

// The files of a new service that Ferry writes, besides routes.rs.
var rustOwn = []string{"Cargo.toml", "Cargo.lock", "src/main.rs", "src/db.rs", "src/js.rs"}

func (rust) Skeleton(dir, databaseEnv string) error {
	files := map[string]string{".gitignore": "target\n", "src/routes.rs": rustFile("skeleton/src/routes.rs")}
	for _, n := range rustOwn {
		files[n] = rustFile("skeleton/" + n)
	}
	return skeleton(dir, databaseEnv, files)
}

var (
	rustDatabase = regexp.MustCompile(`std::env::var\("(\w+)"\)`)
	rustPool     = regexp.MustCompile(`(const POOL_SIZE: usize = )[1-9]\d*;`)
)

// Read refuses changes to the files that decide what is downloaded and which
// programs cargo starts, and to the start of the program, where Ferry puts its
// switches.
func (rust) Read(dir string) ([]sandbox.File, error) {
	files, have, err := read(dir, "target")
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		base := path.Base(f.Path)
		other := (base == "Cargo.toml" || base == "Cargo.lock") && f.Path != base
		if other || strings.Contains("/"+f.Path, "/.cargo/") || slices.Contains([]string{"build.rs", "rust-toolchain", "rust-toolchain.toml", "clippy.toml", ".clippy.toml"}, base) {
			return nil, fmt.Errorf("%s isn't allowed: it changes how the service is built", f.Path)
		}
	}
	for _, n := range rustOwn {
		want := rustFile("skeleton/" + n)
		got := have[n]
		if n == "src/main.rs" {
			if m := rustDatabase.FindStringSubmatch(got); m != nil {
				want = strings.ReplaceAll(want, "{{DATABASE_ENV}}", m[1])
			}
			got, want = rustPool.ReplaceAllString(got, "${1}N;"), rustPool.ReplaceAllString(want, "${1}N;")
		}
		if got != want {
			return nil, fmt.Errorf("%s was changed. Ferry needs its own version%s", n, map[bool]string{true: "; only POOL_SIZE may differ"}[n == "src/main.rs"])
		}
	}
	return files, nil
}

//go:embed rust/skeleton/service.rs
var testRust []byte

func (rust) Test() Test { return Test{"tests/service.rs", testRust, "cargo test --locked"} }

func (rust) Docker() (file, ignore []byte) {
	return []byte(`FROM ` + sandbox.RustImage + ` AS build
WORKDIR /src
COPY Cargo.toml Cargo.lock ./
RUN mkdir src && echo 'fn main() {}' > src/main.rs && cargo build --release --locked && rm -r src
COPY src src
RUN touch src/main.rs && cargo build --release --locked

FROM gcr.io/distroless/cc-debian12:nonroot
COPY --from=build /src/target/release/service /service
USER 65532:65532
CMD ["/service"]
`), []byte("target\ntests\ntestdata\n*.md\nmigration.json\ncode.json\n.git\n.env*\n")
}

// rustClean goes before every use of the shared folder for builds. Cargo looks
// at dates to decide what is new, and files in the sandbox all have the same
// one: without this it could take an older version of the service for this one.
// Cargo itself removes them, because versions of cargo keep them in different
// places.
const rustClean = `set -e
exec 9>/cache/lock; flock 9
cargo clean --release --locked -p "$(sed -n 's/^name = "\(.*\)"/\1/p' Cargo.toml | head -1)"
`

// cargo runs a command on the source of the new service, without a network.
func (r rust) cargo(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File, kind, command string, sp sandbox.Spec) (string, error) {
	if err := r.packages(ctx, s, "skeleton"); err != nil {
		return "", err
	}
	src, err := s.Volume(ctx, files)
	if err != nil {
		return "", err
	}
	cache, err := s.Cache(ctx, kind)
	if err != nil {
		return "", err
	}
	home, err := s.Cache(ctx, "cargo")
	if err != nil {
		return "", err
	}
	sp.Image, sp.Args, sp.Dir, sp.Memory, sp.TmpExec = sandbox.RustImage, []string{"sh", "-c", rustClean + command}, "/src", "3g", true
	if sp.Volumes == nil {
		sp.Volumes = map[string]string{}
	}
	sp.Volumes["/src"], sp.Volumes["/cache"], sp.Volumes["/cargo"] = src, cache, home
	sp.Write = append(sp.Write, "/cache")
	if sp.Env == nil {
		sp.Env = map[string]string{}
	}
	sp.Env["CARGO_HOME"], sp.Env["CARGO_TARGET_DIR"], sp.Env["CARGO_NET_OFFLINE"], sp.Env["CARGO_TERM_QUIET"] = "/cargo", "/cache/target", "true", "true"
	return s.Run(ctx, sp)
}

// packages downloads what Cargo.lock names, for the service ("skeleton") or for
// Ferry's own helper ("mutate").
func (rust) packages(ctx context.Context, s *sandbox.Sandbox, of string) error {
	home, err := s.Cache(ctx, "cargo")
	if err != nil {
		return err
	}
	src, err := s.Volume(ctx, []sandbox.File{{Path: "Cargo.toml", Data: []byte(rustFile(of + "/Cargo.toml"))}, {Path: "Cargo.lock", Data: []byte(rustFile(of + "/Cargo.lock"))},
		{Path: "src/main.rs", Data: []byte("fn main() {}")}})
	if err != nil {
		return err
	}
	sp := sandbox.Spec{Image: sandbox.RustImage, Dir: "/src", Env: map[string]string{"CARGO_HOME": "/cargo"}, Memory: "1g",
		Args: []string{"cargo", "fetch", "--quiet", "--locked", "--offline"}, Volumes: map[string]string{"/src": src, "/cargo": home}, Write: []string{"/cargo"}}
	if _, err := s.Run(ctx, sp); err == nil {
		return nil // all there from an earlier run
	}
	sp.Args = sp.Args[:4]
	if _, err := s.Download(ctx, sp); err != nil {
		return fmt.Errorf("download the Rust packages: %w", err)
	}
	return nil
}

func sum(files []sandbox.File) string {
	h := sha256.New()
	fmt.Fprintln(h, sandbox.RustImage)
	for _, f := range files {
		fmt.Fprintf(h, "%q %d\n%s\n", f.Path, len(f.Data), f.Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (r rust) Build(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (*Built, error) {
	out, err := s.Volume(ctx, nil)
	if err != nil {
		return nil, err
	}
	// The same source gives the same program, so it is built once.
	text, err := r.cargo(ctx, s, rustOnly(files), "rust", fmt.Sprintf(`p=/cache/bin/%s
[ -f $p ] || { cargo build --release --locked; mkdir -p /cache/bin; cp /cache/target/release/service $p.new; mv $p.new $p; }
touch $p; cp $p /out/service
ls -t /cache/bin/* | tail -n +30 | xargs -r rm -f`, sum(rustOnly(files))), sandbox.Spec{Volumes: map[string]string{"/out": out}, Write: []string{"/out"}})
	var ee *sandbox.ExitError
	if errors.As(err, &ee) {
		return nil, &BuildError{strings.TrimSpace(text)}
	}
	return &Built{volume: out, image: sandbox.RustImage}, err
}

// rustOnly leaves out files that aren't compiled, such as tests.
func rustOnly(files []sandbox.File) (out []sandbox.File) {
	for _, f := range files {
		if strings.HasPrefix(f.Path, "src/") || f.Path == "Cargo.toml" || f.Path == "Cargo.lock" {
			out = append(out, f)
		}
	}
	return out
}

// BuildRace has nothing to do: Cargo.toml forbids unsafe code, and without it
// the compiler refuses data races.
func (rust) BuildRace(context.Context, *sandbox.Sandbox, []sandbox.File) (*Built, error) {
	return nil, nil
}

const (
	clippy = "clippy" // in the version of the compiler
	audit  = "0.23.0"
)

// tools makes a volume with clippy and cargo-audit.
func (rust) tools(ctx context.Context, s *sandbox.Sandbox) (string, error) {
	tools, err := s.Cache(ctx, "rusttools")
	if err != nil {
		return "", err
	}
	get := fmt.Sprintf(`set -e
exec 9>/tools/lock; flock 9
v=$(rustc --version | cut -d' ' -f2)-%s
[ "$(cat /tools/version 2>/dev/null)" = "$v" ] && exit
rm -rf /tools/rustup /tools/bin; cp -r /usr/local/rustup /tools/rustup
RUSTUP_HOME=/tools/rustup rustup component add %s
cargo install --quiet --locked --root /tools --version %s cargo-audit
echo "$v" > /tools/version`, audit, clippy, audit)
	if _, err := s.Download(ctx, sandbox.Spec{Image: sandbox.RustImage, Args: []string{"sh", "-c", get}, Memory: "3g", TmpExec: true,
		Env: map[string]string{"CARGO_HOME": "/tools/cargo", "CARGO_TARGET_DIR": "/tools/build"}, Volumes: map[string]string{"/tools": tools}, Write: []string{"/tools"}}); err != nil {
		return "", fmt.Errorf("get clippy and cargo-audit: %w", err)
	}
	return tools, nil
}

func (r rust) Lint(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (string, error) {
	tools, err := r.tools(ctx, s)
	if err != nil {
		return "", err
	}
	found, err := r.look(ctx, s, files)
	if err != nil {
		return "", err
	}
	var hidden []string
	for _, f := range found {
		for _, h := range f.Hidden {
			hidden = append(hidden, fmt.Sprintf("%s, %s isn't a macro that Ferry can look into", f.Path, h))
		}
	}
	if len(hidden) > 0 {
		return strings.Join(hidden, "\n"), nil
	}
	out, err := r.cargo(ctx, s, rustOnly(files), "rustlint", `cargo clippy --release --locked -- -D warnings -D clippy::unwrap_used -D clippy::expect_used -D clippy::panic -D clippy::todo -D clippy::unimplemented -D clippy::exit -A clippy::too_many_arguments`,
		sandbox.Spec{Env: map[string]string{"RUSTUP_HOME": "/tools/rustup"}, Volumes: map[string]string{"/tools": tools}})
	var ee *sandbox.ExitError
	if errors.As(err, &ee) {
		return strings.TrimSpace(out), nil
	}
	return "", err
}

// Vulnerable checks Cargo.lock, which is Ferry's own, so this step may use the
// internet. It can't tell whether the service uses the code in question.
func (r rust) Vulnerable(ctx context.Context, s *sandbox.Sandbox, _ []sandbox.File) (string, error) {
	tools, err := r.tools(ctx, s)
	if err != nil {
		return "", err
	}
	src, err := s.Volume(ctx, []sandbox.File{{Path: "Cargo.lock", Data: []byte(rustFile("skeleton/Cargo.lock"))}})
	if err != nil {
		return "", err
	}
	out, err := s.Download(ctx, sandbox.Spec{Image: sandbox.RustImage, Args: []string{"sh", "-c", "exec 9>/tools/lock; flock 9; /tools/bin/cargo-audit audit --quiet --db /tools/db --file /src/Cargo.lock"}, Memory: "1g",
		Env: map[string]string{"CARGO_HOME": "/tools/cargo"}, Volumes: map[string]string{"/tools": tools, "/src": src}, Write: []string{"/tools"}})
	var ee *sandbox.ExitError
	if errors.As(err, &ee) {
		if !strings.Contains(out, "RUSTSEC-") { // it couldn't check
			return "", err
		}
		return strings.TrimSpace(out), nil
	}
	return "", err
}

var (
	rustSilencer = regexp.MustCompile(`#!?\[\s*(?:allow|expect|warn)\b|cfg_attr`)
	rustPlace    = regexp.MustCompile(`\b(src/[\w./-]+\.rs:\d+)`)
)

func (rust) Silenced(files []sandbox.File) []string {
	return silenced(slices.DeleteFunc(slices.Clone(files), func(f sandbox.File) bool { return slices.Contains(rustOwn, f.Path) }), ".rs", rustSilencer)
}

func (rust) Places(logs string) []string { return places(logs, rustPlace) }

// looked is what Ferry's helper says about one file. See rust/mutate.
type looked struct {
	Path   string
	Error  *string
	Places []struct {
		From, To, Line      int
		Before, After, What string
	}
	SQL    []int
	Hidden []string
}

// look runs the helper, which reads Rust with a real parser. It runs no code of
// the new service.
func (r rust) look(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) ([]looked, error) {
	type input struct {
		Path string `json:"path"`
		Text string `json:"text"`
	}
	in := []input{}
	for _, f := range files {
		if strings.HasPrefix(f.Path, "src/") && path.Ext(f.Path) == ".rs" && !slices.Contains(rustOwn, f.Path) {
			in = append(in, input{f.Path, string(f.Data)})
		}
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	if err := r.packages(ctx, s, "mutate"); err != nil {
		return nil, err
	}
	helper := []sandbox.File{{Path: "Cargo.toml", Data: []byte(rustFile("mutate/Cargo.toml"))}, {Path: "Cargo.lock", Data: []byte(rustFile("mutate/Cargo.lock"))}, {Path: "src/main.rs", Data: []byte(rustFile("mutate/src/main.rs"))}}
	out, err := r.cargo(ctx, s, append(helper, sandbox.File{Path: "input.json", Data: b}), "rusthelper", fmt.Sprintf(`p=/cache/%s
[ -f $p ] || { rm -f /cache/[0-9a-f]*; rm -rf /cache/target; cargo build --release --locked; cp /cache/target/release/ferry-mutate $p.new; mv $p.new $p; }
$p input.json`, sum(helper)), sandbox.Spec{})
	if err != nil {
		return nil, fmt.Errorf("read the new code: %w", err)
	}
	var found []looked
	if err := json.Unmarshal([]byte(out), &found); err != nil {
		return nil, fmt.Errorf("read the new code: %.300s", out)
	}
	for _, f := range found {
		if f.Error != nil {
			return nil, &BuildError{*f.Error}
		}
	}
	return found, nil
}

func (r rust) BuiltSQL(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (out []string, err error) {
	found, err := r.look(ctx, s, files)
	for _, f := range found {
		for _, l := range f.SQL {
			out = append(out, fmt.Sprintf("%s:%d", f.Path, l))
		}
	}
	return out, err
}

// The parts of Ferry's main.rs that take the switches.
var rustHooks = [][2]string{
	{"mod db;\n", "#![allow(warnings)]\nmod db;\nmod ferryswitch;\n"},
	{"router.layer(from_fn(logged))", "router.layer(from_fn(logged)).layer(from_fn(ferryswitch::reached))"},
}

// change puts every change except the dropped ones into the code.
func (rust) change(files []sandbox.File, found []looked, drop map[int]bool) (out []sandbox.File, kept, refused []Change, spans map[string][]span) {
	id := 0
	spans = map[string][]span{}
	texts := map[string][]byte{}
	for _, f := range found {
		i := slices.IndexFunc(files, func(x sandbox.File) bool { return x.Path == f.Path })
		m := &mutator{src: files[i].Data}
		for _, p := range f.Places {
			id++
			c := Change{id, f.Path, p.Line, p.What}
			if drop[id] {
				refused = append(refused, c)
				continue
			}
			kept = append(kept, c)
			n := strconv.Itoa(id)
			m.ins = append(m.ins, insert{p.From, strings.ReplaceAll(p.Before, "#", n), id}, insert{p.To, strings.ReplaceAll(p.After, "#", n), -id})
		}
		text, sp := m.apply()
		texts[f.Path], spans[f.Path] = []byte(text), sp
	}
	for _, f := range files {
		if t, ok := texts[f.Path]; ok {
			f.Data = t
		}
		if f.Path == "src/main.rs" {
			s := string(f.Data)
			for _, h := range rustHooks {
				s = strings.Replace(s, h[0], h[1], 1)
			}
			f.Data = []byte(s)
		}
		out = append(out, f)
	}
	return append(out, sandbox.File{Path: "src/ferryswitch.rs", Data: []byte(rustFile("skeleton/ferryswitch.rs"))}), kept, refused, spans
}

type rustSpan struct {
	File      string `json:"file_name"`
	From      int    `json:"byte_start"`
	To        int    `json:"byte_end"`
	Primary   bool   `json:"is_primary"`
	Expansion *struct {
		Span rustSpan `json:"span"`
	} `json:"expansion"`
}

// refused finds the changes that the compiler didn't accept. It returns how
// many are new, and the errors that no change explains.
func (rust) refused(output string, spans map[string][]span, drop map[int]bool) (n int, other []string) {
	for l := range strings.Lines(output) {
		var m struct {
			Message struct {
				Level, Message string
				Spans          []rustSpan
			}
		}
		if json.Unmarshal([]byte(l), &m) != nil || m.Message.Level != "error" || len(m.Message.Spans) == 0 {
			continue
		}
		explained := false
		for _, sp := range m.Message.Spans {
			if !sp.Primary {
				continue
			}
			for sp.Expansion != nil && spans[sp.File] == nil {
				sp = sp.Expansion.Span
			}
			var in []span
			for _, c := range spans[sp.File] {
				if c.from <= sp.From && sp.To <= c.to {
					in = append(in, c)
				}
			}
			slices.SortFunc(in, func(a, b span) int { return cmp.Compare(a.to-a.from, b.to-b.from) })
			for _, c := range in {
				explained = true
				if !drop[c.id] {
					drop[c.id] = true
					n++
				}
				break // the smallest is the closest
			}
		}
		if !explained {
			other = append(other, m.Message.Message)
		}
	}
	return n, other
}

// changedBefore remembers what the compiler refused, because several sandboxes
// build the same changed code.
var changedBefore sync.Map

func (r rust) BuildChanged(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (*Changed, error) {
	files = rustOnly(files)
	for _, h := range rustHooks {
		if i := slices.IndexFunc(files, func(f sandbox.File) bool { return f.Path == "src/main.rs" }); i < 0 || !strings.Contains(string(files[i].Data), h[0]) {
			return nil, errors.New("src/main.rs isn't the one that Ferry wrote")
		}
	}
	found, err := r.look(ctx, s, files)
	if err != nil {
		return nil, err
	}
	key := sum(files)
	drop := map[int]bool{}
	before, known := changedBefore.Load(key)
	if known {
		drop = before.(map[int]bool)
	}
	for range 20 {
		out, kept, refused, spans := r.change(files, found, drop)
		if !known {
			// Its errors come as data, with places.
			text, err := r.cargo(ctx, s, out, "rust", "cargo check --release --locked --message-format=json", sandbox.Spec{})
			var ee *sandbox.ExitError
			if errors.As(err, &ee) {
				if n, other := r.refused(text, spans, drop); n == 0 {
					return nil, fmt.Errorf("put deliberate changes into the new code: %.1000s", cmp.Or(strings.Join(other, "\n"), text))
				}
				continue
			}
			if err != nil {
				return nil, err
			}
			changedBefore.Store(key, drop)
		}
		b, err := r.Build(ctx, s, out)
		if err != nil {
			return nil, err
		}
		return &Changed{b, kept, refused}, nil
	}
	return nil, errors.New("couldn't put deliberate changes into the new code")
}

func (rust) Traps(packages []string) string { return withTraps(rustTraps, rustPackageTraps, packages) }

// These say the same as for Go where it doesn't depend on the language.
var rustPackageTraps = slices.DeleteFunc(slices.Clone(packageTraps), func(t struct{ name, text string }) bool { return t.name == "pg" })

const rustTraps = `- A missing JSON field and null are different in JavaScript, and v["x"] of serde_json gives Null for both. Use v.get("x") where it matters.
- JavaScript numbers are floating point, and 1.0 is an integer. Value::as_i64 refuses 1.0 and 1e2. Use js::number, which also gives Infinity for 1e400.
- serde_json writes 1.0 where JSON.stringify writes 1, and 1e21 where it writes 1e+21. Write numbers with js::num or js::string.
- serde_json refuses half an emoji (\ud83d alone) and deep nesting, JSON.parse accepts both. Use js::parse, which reads up to 1000 levels: a full stack would end the whole service, not only one request.
- pg returns bigint and numeric columns as text, so clients may see "12" and not 12. Read the old code for conversions.
- .length counts UTF-16 units: an emoji counts as 2. Use js::units. len() counts bytes, and slicing text inside a character panics.
- Dates from toISOString() always have three decimals and end in Z. Read a timestamptz as jiff::Timestamp and write it with js::iso.
- JavaScript regular expressions can look ahead and behind, Rust's can't. \d, \w and \s are ASCII in JavaScript except \s, and Unicode in Rust: write [0-9] or use (?-u).
- Truthiness: 0, "", null, undefined and NaN are false, but [] and {} are true.
- JSON.parse accepts any value, also a number or a text alone, and rejects text after it. The last of two equal keys wins, at the place of the first.
- hyper answers 400 by itself, before any code of the service runs, if the path has a raw <, > or backtick, the query has a raw <, > or ", or either isn't UTF-8. Node accepts these. Nothing in the service can change that: if clients send such requests, skip the route, or convert to Go.
- axum's Router answers 405 for other methods and redirects nothing. Its Path takes %2F as a slash inside a part, and its Json and Query answer their own errors. Reading the request yourself is often simpler.
- new URL(req.url, base).pathname resolves . and .. (also written %2e), turns \ into / and reads //name/x as a host with the path /x. uri().path() does none of that.
- Math.round(-2.5) is -2, and f64::round gives -3. Use js::round.
- "SELECT price::text ... ORDER BY price" sorts by the text, because the result column has the same name. Write ORDER BY products.price.
- new Date(text) accepts far more than ISO dates, and the rest is defined only by the JavaScript engine. If clients can send any text, skip the route.
- (0.125).toFixed(2) is "0.13", and format!("{:.2}") gives 0.12: toFixed rounds an exact half up.
- Password hashes block a thread. Run them in tokio::task::spawn_blocking, and at most four at once like Node.
- StatusCode::PAYLOAD_TOO_LARGE and Node both say "Payload Too Large". Other names can differ.
- Node reads the bytes of a header as Latin-1, so "ü" in UTF-8 arrives as "Ã¼". HeaderValue::to_str refuses such bytes: use as_bytes().
- Invalid UTF-8 in a body becomes U+FFFD in Node: String::from_utf8_lossy does the same.
- new Pool({max: 20}) allows 20 database connections, and 10 if max is missing. Set POOL_SIZE in main.rs to the same number.
- jsonwebtoken for Node checks only that exp and nbf are numbers, and allows no leeway. The Rust package requires exp and allows 60 seconds by default: set required_spec_claims, leeway and validate_nbf.
- A header or cookie that is set before an error is thrown stays in the error's answer.
- One request's code runs at a time between waits in JavaScript. In Rust, a check and a later change can have another request in between, even with a lock around each.`
