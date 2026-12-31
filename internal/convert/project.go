// Package convert guides and checks the rewrite of a service in another
// language. It makes no AI requests: it prepares tasks, and judges the code
// that a person or a coding assistant writes by comparing it with the old
// service.
package convert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"ferry/internal/convert/nodejs"
	"ferry/internal/convert/sandbox"
)

// ConfigFile holds settings that can't be found out. It is optional.
const ConfigFile = "ferry-convert.json"

// Config is the content of ConfigFile.
type Config struct {
	// Start is the command, such as ["node", "server.js"].
	Start []string `json:"start,omitempty"`
	// Build is an npm script to run first.
	Build string `json:"build,omitempty"`
	// Env has settings for the sandbox. Use test values only.
	Env map[string]string `json:"env,omitempty"`
	// DatabaseEnv names the setting with the connection string.
	DatabaseEnv string `json:"database_env,omitempty"`
	// Schema names SQL files, or folders with migrations. They run in this order
	// and may include starting rows.
	Schema Paths `json:"schema,omitempty"`
	// Requests is a recording to compare with.
	Requests string `json:"requests,omitempty"`
	// Routes are needed if Ferry doesn't know the framework.
	Routes []nodejs.Route `json:"routes,omitempty"`
}

// Paths is one path or a list of them.
type Paths []string

// UnmarshalJSON accepts both.
func (p *Paths) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*p = nil
		if one != "" {
			*p = Paths{one}
		}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(p))
}

// Project is an old service on this computer.
type Project struct {
	Dir    string
	Config Config
	Files  []sandbox.File
	// Kept out lists files that nobody gets to see, and why.
	KeptOut []Note
	Package Package
	Schema  []byte
}

// Note is something the user should know.
type Note struct{ Where, What string }

// Package is the part of package.json that matters here.
type Package struct {
	Main         string            `json:"main"`
	Scripts      map[string]string `json:"scripts"`
	Dependencies map[string]string `json:"dependencies"`
}

const (
	maxFiles = 5000
	maxBytes = 50 << 20
)

var secretFile = regexp.MustCompile(`(?i)(^|/)(\.env(\..*)?|\.npmrc|\.netrc|.*\.(pem|key|p12|pfx|jks|keystore)|id_(rsa|dsa|ecdsa|ed25519)|credentials(\.json)?|\.git-credentials|service-?account.*\.json)$`)
var exampleFile = regexp.MustCompile(`(?i)\.(example|sample|template|dist)$`)

// Load reads a project without running any of it.
func Load(ctx context.Context, dir string) (*Project, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	p := &Project{Dir: dir}
	names, err := list(ctx, dir)
	if err != nil {
		return nil, err
	}
	ignore := patterns(filepath.Join(dir, ".ferryignore"))
	size := 0
	for _, n := range names {
		slash := filepath.ToSlash(n)
		if secretFile.MatchString(slash) && !exampleFile.MatchString(slash) {
			p.KeptOut = append(p.KeptOut, Note{slash, "its name says that it holds secrets"})
			continue
		}
		if ignored(slash, ignore) {
			p.KeptOut = append(p.KeptOut, Note{slash, "listed in .ferryignore"})
			continue
		}
		fi, err := os.Lstat(filepath.Join(dir, n))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			p.KeptOut = append(p.KeptOut, Note{slash, "it is a link and not a file"})
			continue
		}
		if size += int(fi.Size()); size > maxBytes || len(p.Files) >= maxFiles {
			return nil, fmt.Errorf("the project has more than %d files or %d MB; leave out what the service doesn't need with .ferryignore", maxFiles, maxBytes>>20)
		}
		b, err := os.ReadFile(filepath.Join(dir, n)) //nolint:gosec // a regular file in the project the user named
		if err != nil {
			return nil, err
		}
		p.Files = append(p.Files, sandbox.File{Path: slash, Data: b})
	}
	raw := p.file("package.json")
	if raw == nil {
		return nil, fmt.Errorf("%s has no package.json; Ferry converts Node.js services", dir)
	}
	if err := json.Unmarshal(raw, &p.Package); err != nil {
		return nil, fmt.Errorf("package.json: %w", err)
	}
	if p.file("package-lock.json") == nil {
		return nil, errors.New("package-lock.json is missing; make it with: npm install --package-lock-only")
	}
	if c := p.file(ConfigFile); c != nil {
		d := json.NewDecoder(bytes.NewReader(c))
		d.DisallowUnknownFields()
		if err := d.Decode(&p.Config); err != nil {
			return nil, fmt.Errorf("%s: %w", ConfigFile, err)
		}
	}
	if p.Config.DatabaseEnv == "" {
		p.Config.DatabaseEnv = "DATABASE_URL"
	}
	if p.Schema, err = p.readSchema(); err != nil {
		return nil, err
	}
	return p, p.findStart()
}

// undo matches files that take a migration back.
var undo = regexp.MustCompile(`(?i)(^|[._-])(down|undo|rollback)\.sql$`)

// readSchema joins the SQL files. Migrations in a folder run in the order of
// their names, as Prisma and Drizzle do.
func (p *Project) readSchema() ([]byte, error) {
	var all []byte
	for _, s := range p.Config.Schema {
		n := 0
		err := filepath.WalkDir(p.path(s), func(f string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if f != p.path(s) && (!strings.HasSuffix(f, ".sql") || undo.MatchString(filepath.Base(f))) {
				return nil
			}
			b, err := os.ReadFile(f) //nolint:gosec // named by the user
			n++
			all = append(append(all, b...), '\n')
			return err
		})
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, fmt.Errorf("%s has no SQL files", s)
		}
	}
	return all, nil
}

// path is relative to the project unless it is absolute.
func (p *Project) path(f string) string {
	if filepath.IsAbs(f) {
		return f
	}
	return filepath.Join(p.Dir, f)
}

func (p *Project) file(name string) []byte {
	for _, f := range p.Files {
		if f.Path == name {
			return f.Data
		}
	}
	return nil
}

func (p *Project) findStart() error {
	if len(p.Config.Start) == 0 {
		f := strings.Fields(p.Package.Scripts["start"])
		if len(f) > 1 && slices.Contains([]string{"tsx", "ts-node"}, f[0]) {
			f[0] = "node" // Node.js runs TypeScript by itself
		}
		if len(f) == 0 && p.Package.Main != "" {
			f = []string{"node", p.Package.Main}
		}
		p.Config.Start = f
	}
	if s := p.Config.Start; len(s) < 2 || s[0] != "node" || strings.ContainsAny(strings.Join(s, " "), "&|;<>$`") {
		return fmt.Errorf(`can't tell how to start the service. Add %s with: {"start": ["node", "server.js"]}`, ConfigFile)
	}
	if p.Config.Build != "" && p.Package.Scripts[p.Config.Build] == "" {
		return fmt.Errorf("package.json has no script %q", p.Config.Build)
	}
	return nil
}

// list prefers the files that Git knows, because others are often private.
func list(ctx context.Context, dir string) ([]string, error) {
	c := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ".") //nolint:gosec // no shell
	if out, err := c.Output(); err == nil {
		if names := strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 }); len(names) > 0 {
			slices.Sort(names)
			return slices.DeleteFunc(slices.Compact(names), func(n string) bool { return strings.Contains("/"+n, "/node_modules/") }), nil
		}
	}
	var names []string
	err := filepath.WalkDir(dir, func(f string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); f != dir && (n == "node_modules" || n == ".git") {
				return filepath.SkipDir
			}
			return nil
		}
		n, err := filepath.Rel(dir, f)
		if names = append(names, n); len(names) > 20*maxFiles {
			return errors.New("too many files")
		}
		return err
	})
	return names, err
}

func patterns(file string) (out []string) {
	b, err := os.ReadFile(file) //nolint:gosec // inside the project
	if err != nil {
		return nil
	}
	for l := range strings.Lines(string(b)) {
		if l = strings.Trim(strings.TrimSpace(l), "/"); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

// ignored matches a pattern with the whole path, any folder above it, or any
// single name in it.
func ignored(name string, patterns []string) bool {
	parts := strings.Split(name, "/")
	for _, pat := range patterns {
		for i := range parts {
			if ok, _ := path.Match(pat, strings.Join(parts[:i+1], "/")); ok {
				return true
			}
			if ok, _ := path.Match(pat, parts[i]); ok {
				return true
			}
		}
	}
	return false
}

// limits of the first version, by package name.
var unsupported = map[string]string{
	"koa": otherFramework, "@hapi/hapi": otherFramework, "hono": otherFramework,
	"typeorm": otherORM, "sequelize": otherORM, "@mikro-orm/core": otherORM,
	"@nestjs/websockets": "WebSockets can't be converted", "@fastify/websocket": "WebSockets can't be converted",
	"@nestjs/microservices": "only HTTP with JSON can be converted", "@nestjs/graphql": "GraphQL isn't supported", "mercurius": "GraphQL isn't supported",
	"mongoose": "only PostgreSQL is supported", "mongodb": "only PostgreSQL is supported", "mysql": "only PostgreSQL is supported", "mysql2": "only PostgreSQL is supported",
	"ws": "WebSockets can't be converted", "socket.io": "WebSockets can't be converted", "@grpc/grpc-js": "gRPC can't be converted",
}

var attention = map[string]string{
	"node-cron": "scheduled jobs aren't checked", "cron": "scheduled jobs aren't checked", "agenda": "scheduled jobs aren't checked",
	"bull": "queues aren't checked", "bullmq": "queues aren't checked", "amqplib": "queues aren't checked", "kafkajs": "queues aren't checked",
	"redis": "the sandbox has no Redis, so routes that use it can't be proven", "ioredis": "the sandbox has no Redis, so routes that use it can't be proven",
	"axios": outside, "got": outside, "node-fetch": outside, "undici": outside, "nodemailer": outside, "stripe": outside,
	"@nestjs/schedule": "scheduled jobs aren't checked", "@nestjs/bull": "queues aren't checked", "@nestjs/bullmq": "queues aren't checked",
	"@nestjs/axios": outside, "@fastify/multipart": "file uploads aren't supported yet", "@fastify/view": "HTML pages aren't supported",
	"@nestjs/throttler":   "limits on the number of requests can hide other answers; raise them with env",
	"@fastify/rate-limit": "limits on the number of requests can hide other answers; raise them with env",
	"postgres":            "Ferry can't show the SQL that goes through this package. Read the old code instead",
	"multer":              "file uploads aren't supported yet", "busboy": "file uploads aren't supported yet",
	"ejs": "HTML pages aren't supported", "pug": "HTML pages aren't supported", "express-handlebars": "HTML pages aren't supported",
}

const (
	otherFramework = "only Express, Fastify, NestJS and plain Node.js are supported"
	otherORM       = "only pg, Prisma, Drizzle and Knex are supported"
)

const outside = "calls to other services can't be answered in the sandbox"

var inSource = []struct {
	re   *regexp.Regexp
	what string
}{
	{regexp.MustCompile(`\bfetch\s*\(|\bhttps?\.(request|get)\s*\(`), outside},
	{regexp.MustCompile(`(?i)\blastval\s*\(`), "lastval() gives other results while Ferry records changed rows"},
	{regexp.MustCompile(`\bsetInterval\s*\(`), "work that repeats in the background isn't checked"},
	{regexp.MustCompile(`\bWebSocket\b`), "WebSockets can't be converted"},
	{regexp.MustCompile(`\b(child_process|worker_threads)\b`), "other processes and threads need attention"},
}

var sourceFile = regexp.MustCompile(`\.(js|mjs|cjs|ts|mts|cts)$`)
var testFile = regexp.MustCompile(`(^|/)(tests?|__tests__|spec)/|\.(test|spec)\.[a-z]+$`)

// Source lists the code of the service, without tests.
func (p *Project) Source() (out []sandbox.File) {
	for _, f := range p.Files {
		if sourceFile.MatchString(f.Path) && !testFile.MatchString(f.Path) {
			out = append(out, f)
		}
	}
	return out
}

// Look reports what can't be converted (stop) and what needs attention, from
// the files alone.
func (p *Project) Look() (stop, attend []Note) {
	for name := range p.Package.Dependencies {
		if w := unsupported[name]; w != "" {
			stop = append(stop, Note{name, w})
		}
		if w := attention[name]; w != "" {
			attend = append(attend, Note{name, w})
		}
	}
	if d := p.Package.Dependencies; d["@prisma/client"] != "" && d["@prisma/adapter-pg"] == "" {
		stop = append(stop, Note{"@prisma/client", "Prisma is supported only with @prisma/adapter-pg. Without it, Prisma needs a program that isn't in its package"})
	}
	var lock struct {
		Packages map[string]struct {
			HasInstallScript bool `json:"hasInstallScript"`
			Dev              bool `json:"dev"`
		} `json:"packages"`
	}
	if json.Unmarshal(p.file("package-lock.json"), &lock) == nil {
		for name, k := range lock.Packages {
			if k.HasInstallScript && !k.Dev {
				_, short, _ := strings.Cut(name, "node_modules/")
				if short == "prisma" || short == "@prisma/engines" {
					continue // only for migrations
				}
				attend = append(attend, Note{short, "its install script isn't run, so it may not work in the sandbox"})
			}
		}
	}
	for _, f := range p.Source() {
		for _, s := range inSource {
			if at := s.re.FindIndex(f.Data); at != nil {
				attend = append(attend, Note{fmt.Sprintf("%s:%d", f.Path, 1+bytes.Count(f.Data[:at[0]], []byte("\n"))), s.what})
			}
		}
	}
	order := func(a, b Note) int { return strings.Compare(a.Where+a.What, b.Where+b.What) }
	slices.SortFunc(stop, order)
	slices.SortFunc(attend, order)
	return stop, attend
}
