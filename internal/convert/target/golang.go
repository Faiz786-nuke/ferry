package target

import (
	"context"
	_ "embed" // for the skeleton
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"ferry/internal/convert/sandbox"
)

var (
	//go:embed skeleton/go.mod.txt
	goMod string
	//go:embed skeleton/go.sum.txt
	goSum string
	//go:embed skeleton/main.go.txt
	mainGo string
	//go:embed skeleton/routes.go.txt
	routesGo string
)

type golang struct{}

func (golang) Name() string     { return "Go" }
func (golang) Images() []string { return []string{sandbox.GoImage, sandbox.LintImage} }
func (golang) Routes() string   { return "routes.go" }

func (golang) Rules() string {
	return "- Only these modules: the standard library, " + strings.Join(allowed(), ", ") + "\n- Don't change go.mod or go.sum"
}

func (golang) Skeleton(dir, databaseEnv string) error {
	return skeleton(dir, databaseEnv, map[string]string{"go.mod": goMod, "go.sum": goSum, "routes.go": routesGo, "main.go": mainGo})
}

//go:embed skeleton/service_test.go.txt
var testGo []byte

func (golang) Test() Test { return Test{"service_test.go", testGo, "go test ./..."} }

func (golang) Docker() (file, ignore []byte) {
	return []byte(`FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /service .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /service /service
USER 65532:65532
CMD ["/service"]
`), []byte("testdata\n*_test.go\n*.md\nmigration.json\ncode.json\n.git\n.env*\n")
}

func allowed() (out []string) {
	for l := range strings.Lines(goMod) {
		if f := strings.Fields(l); len(f) == 2 && strings.Contains(f[0], ".") {
			out = append(out, f[0])
		}
	}
	return out
}

// Read refuses other module files than Ferry's: they decide what is downloaded
// and which programs the go command starts.
func (golang) Read(dir string) ([]sandbox.File, error) {
	files, have, err := read(dir, "vendor")
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if base := filepath.Base(f.Path); (base == "go.mod" || base == "go.work") && f.Path != "go.mod" {
			return nil, fmt.Errorf("%s isn't allowed: the new service is one module", f.Path)
		}
	}
	if have["go.mod"] != goMod || have["go.sum"] != goSum {
		return nil, fmt.Errorf("go.mod or go.sum was changed. Only these modules may be used: %s", strings.Join(allowed(), ", "))
	}
	return files, nil
}

const goEnv = "GOFLAGS=-mod=readonly GOPROXY=off GOTOOLCHAIN=local CGO_ENABLED=0 GOCACHE=/cache GOTELEMETRY=off"

func env(s string) map[string]string {
	m := map[string]string{}
	for f := range strings.FieldsSeq(s) {
		k, v, _ := strings.Cut(f, "=")
		m[k] = v
	}
	return m
}

// Build compiles the new service. No generated code runs in this step, so it
// may use the shared cache.
func (golang) Build(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (*Built, error) {
	return build(ctx, s, files, sandbox.GoImage, goEnv, "gobuild", "go vet ./... && go build -trimpath -o /out/service .")
}

// BuildRace compiles it with the race detector, which needs a C compiler.
func (golang) BuildRace(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (*Built, error) {
	b, err := build(ctx, s, files, sandbox.LintImage, goEnv+" CGO_ENABLED=1", "gorace", "go build -race -trimpath -o /out/service .")
	if err != nil {
		return nil, err
	}
	b.memory = "2g"
	return b, nil
}

func build(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File, image, settings, kind, command string) (*Built, error) {
	out, err := s.Volume(ctx, nil)
	if err != nil {
		return nil, err
	}
	text, err := goTool(ctx, s, files, image, settings, kind, command, map[string]string{"/out": out})
	var ee *sandbox.ExitError
	if errors.As(err, &ee) {
		return nil, &BuildError{strings.TrimSpace(text)}
	}
	return &Built{volume: out, image: image}, err
}

// goTool runs a command on the source of the new service, without a network.
func goTool(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File, image, settings, kind, command string, more map[string]string) (string, error) {
	mods, err := modules(ctx, s)
	if err != nil {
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
	sp := sandbox.Spec{Image: image, Args: []string{"sh", "-c", command}, Env: env(settings), Dir: "/src", Memory: "2g", TmpExec: true,
		Volumes: map[string]string{"/src": src, "/go/pkg/mod": mods, "/cache": cache}, Write: []string{"/cache"}}
	for dir, v := range more {
		sp.Volumes[dir] = v
		if dir == "/out" {
			sp.Write = append(sp.Write, dir)
		}
	}
	return s.Run(ctx, sp)
}

//go:embed skeleton/golangci.yml
var lintRules string

// Lint checks the code with security rules. It returns the findings.
func (golang) Lint(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (string, error) {
	files = append(slices.Clone(files), sandbox.File{Path: ".ferry-lint.yml", Data: []byte(lintRules)})
	out, err := goTool(ctx, s, files, sandbox.LintImage, goEnv+" GOLANGCI_LINT_CACHE=/cache/lint", "golint",
		"golangci-lint run --config .ferry-lint.yml --show-stats=false ./...", nil)
	var ee *sandbox.ExitError
	if errors.As(err, &ee) {
		return strings.TrimSpace(out), nil
	}
	return "", err
}

// Vulnerable checks for known vulnerabilities in the code that is really used.
// The list is downloaded first, in a step that doesn't see the service.
func (golang) Vulnerable(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (string, error) {
	tools, err := s.Cache(ctx, "govuln")
	if err != nil {
		return "", err
	}
	const get = `set -e; cd /tools
[ -x govulncheck ] || GOBIN=/tools go install golang.org/x/vuln/cmd/govulncheck@v1.11.0
[ -n "$(find db.zip -mmin -1440 2>/dev/null)" ] || { wget -q -O /tmp/db.zip https://vuln.go.dev/vulndb.zip; mkdir -p db; unzip -qo /tmp/db.zip -d db; mv /tmp/db.zip db.zip; }`
	if _, err := s.Download(ctx, sandbox.Spec{Image: sandbox.GoImage, Args: []string{"sh", "-c", get}, Memory: "2g", TmpExec: true,
		Env:     map[string]string{"GOTOOLCHAIN": "local", "GOPATH": "/tmp/go", "GOCACHE": "/tmp/c", "GOFLAGS": "-modcacherw"},
		Volumes: map[string]string{"/tools": tools}, Write: []string{"/tools"}}); err != nil {
		return "", fmt.Errorf("get the list of known vulnerabilities: %w", err)
	}
	out, err := goTool(ctx, s, files, sandbox.GoImage, goEnv, "gobuild", "/tools/govulncheck -db file:///tools/db ./...", map[string]string{"/tools": tools})
	var ee *sandbox.ExitError
	if errors.As(err, &ee) {
		return strings.TrimSpace(out), nil
	}
	return "", err
}

func modules(ctx context.Context, s *sandbox.Sandbox) (string, error) {
	mods, err := s.Cache(ctx, "gomod")
	if err != nil {
		return "", err
	}
	src, err := s.Volume(ctx, []sandbox.File{{Path: "go.mod", Data: []byte(goMod)}, {Path: "go.sum", Data: []byte(goSum)}})
	if err != nil {
		return "", err
	}
	sp := sandbox.Spec{Image: sandbox.GoImage, Args: []string{"go", "mod", "download"}, Env: map[string]string{"GOTOOLCHAIN": "local", "GOPROXY": "off", "GOCACHE": "/tmp/c"},
		Volumes: map[string]string{"/src": src, "/go/pkg/mod": mods}, Write: []string{"/go/pkg/mod"}, Dir: "/src"}
	if _, err := s.Run(ctx, sp); err == nil {
		return mods, nil // all there from an earlier run
	}
	sp.Env["GOPROXY"] = "https://proxy.golang.org"
	if _, err := s.Download(ctx, sp); err != nil {
		return "", fmt.Errorf("download the Go modules: %w", err)
	}
	return mods, nil
}

func (golang) Traps(packages []string) string { return withTraps(traps, packageTraps, packages) }

var (
	goSilencer = regexp.MustCompile(`//\s*nolint|#nosec`)
	goPlace    = regexp.MustCompile(`(?m)^\s+(?:service/)?([\w./-]+\.go:\d+)`)
)

func (golang) Silenced(files []sandbox.File) []string { return silenced(files, ".go", goSilencer) }

func (golang) Places(logs string) []string { return places(logs, goPlace) }

var packageTraps = []struct{ name, text string }{
	{"express", `- Express: a[]=1&a[]=2 becomes a list, res.json adds "; charset=utf-8", unknown paths get an HTML page, and a trailing slash is ignored.`},
	{"fastify", `- Fastify: unknown addresses get JSON, and a body sent to one is still read, so it can answer 400 or 413 before 404. A bad escape such as %ff answers 400 for any address, as "application/json" without a charset, and its message includes the query. Bytes above ASCII in an address get 400 "Client Error".
- Fastify 5 answers 414 for a parameter longer than 100 characters, Fastify 4 answers 404. Fastify 4 also ends the path at ";". Fastify 4 answers 400 to a body with invalid UTF-8 if the decoded text has another size.
- ajv, which checks the input, converts "5" to 5 and null to "" or 0 where the schema says so, uses the last of two equal keys, skips number limits for 1e400, and stops at the first error. A key named __proto__, or constructor with prototype inside, is refused.
- A response schema leaves out fields that it doesn't list.`},
	{"@nestjs/core", `- NestJS: unknown addresses under the global prefix get JSON with the whole address, others get Express's HTML page. Under the prefix, a bad escape in any part of the path is a 400. The order is body, guard, pipes, handler.
- ParseIntPipe can see a number that ValidationPipe has already converted, so 0x1 and 1e0 may be valid.`},
	{"class-validator", `- class-validator: @IsNumber({ maxDecimalPlaces }) throws for 1e-7, which becomes a 500. @IsDateString also takes weeks, day numbers and signed years. @Length counts an emoji as one character and skips U+FE0F. With whitelist, inherited names such as toString are ignored instead of refused.`},
	{"@prisma/client", `- Prisma refuses some values itself, with another error than the database's: null for a required field, an invalid Date, a whole number from 2^63 on. It writes Decimal without zeros at the end, and fills @updatedAt and uuid() in the client, not in the database.`},
	{"drizzle-orm", `- Drizzle: numeric columns are texts, such as "5.00". A timestamp keeps only milliseconds. $defaultFn and $onUpdate run in the service, not in the database.`},
	{"knex", `- Knex uses parseInt for limit and offset: 1e21 becomes 1, and Infinity leaves the limit out. The message of a database error starts with the SQL text, so clients may see it.`},
	{"pg", `- An insert that fails may or may not use up an id. pgx keeps prepared statements, and PostgreSQL then plans them without the values and takes the id before it checks them. Pass pgx.QueryExecModeCacheDescribe to such an insert, and cast parameters once ($1::date, not $1::text::date).`},
}

const traps = `- A missing JSON field and null are different in JavaScript. In Go both become the zero value: use pointers or json.RawMessage where it matters.
- JavaScript numbers are floating point, and 1.0 is an integer. A Go int field rejects 1.0 and 1e2.
- pg returns bigint and numeric columns as text, so clients may see "12" and not 12. Read the old code for conversions.
- .length counts UTF-16 units: an emoji counts as 2. Use len(utf16.Encode([]rune(s))).
- Dates from toISOString() always have three decimals and end in Z. RFC3339Nano drops trailing zeros.
- JavaScript regular expressions can look ahead and behind, Go's can't. \d and \w are ASCII in both; \s isn't.
- Truthiness: 0, "", null, undefined and NaN are false, but [] and {} are true.
- JSON.parse accepts any value, also a number or a text alone, and rejects text after it. The last of two equal keys wins.
- Go's json package matches field names without regard to case. JavaScript doesn't.
- http.ServeMux cleans paths with a redirect and answers 405 by itself. The old service may do neither.
- new URL(req.url, base).pathname resolves . and .. (also written %2e), turns \ into / and reads //name/x as a host with the path /x. r.URL.Path does none of that, and it is decoded.
- On ARM, Go may join x*y + z into one step that rounds differently. Write float64(x*y) + z. Math.round(x) is math.Floor(x + 0.5).
- SELECT price::text ... ORDER BY price sorts by the text, because the result column has the same name. Write ORDER BY products.price.
- new Date(text) accepts far more than ISO dates, and the rest is defined only by the JavaScript engine. If clients can send any text, skip the route.
- Cutting text in JavaScript can leave half an emoji, which JSON.stringify writes as \ud83d. A Go string can't hold it.
- (0.125).toFixed(2) is "0.13", and FormatFloat gives 0.12: toFixed rounds an exact half up.
- Node runs at most four password hashes (scrypt, pbkdf2) at once. Go runs one for each request, and scrypt needs 16 MB or more each time: limit them.
- http.StatusText(413) is "Request Entity Too Large". Node says "Payload Too Large".
- Node reads the bytes of a header as Latin-1, so "ü" in UTF-8 arrives as "Ã¼". Go keeps the bytes. This matters if a header is stored or sent back.
- JSON.parse reads 1e400 as Infinity, and Go's decoder refuses it. Use json.Decoder with UseNumber, then strconv.ParseFloat, which gives Inf.
- Copying a slice or map for each value that a client sends makes 1000 equal parameters take 100 times as long as they should. Append in place.
- new Pool({max: 20}) allows 20 database connections, and 10 if max is missing. Set cfg.MaxConns in main.go to the same number.
- jsonwebtoken checks only that exp and nbf are numbers. Other claims can be missing or have any type, and golang-jwt's own claim types refuse some of those or accept texts as numbers.
- A header or cookie that is set before an error is thrown stays in the error's answer.
- One request's code runs at a time between waits in JavaScript. In Go, shared data needs a lock.`
