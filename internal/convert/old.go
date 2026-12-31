package convert

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"ferry/internal/convert/nodejs"
	"ferry/internal/convert/sandbox"
	"ferry/internal/convert/trace"
	"ferry/internal/replay"
)

// Old runs the old service in a sandbox.
type Old struct {
	p    *Project
	s    *sandbox.Sandbox
	app  string // volume with the service and its packages
	hook string
}

// Install copies the service into the sandbox. Packages are downloaded before
// any source is there, and their install scripts don't run.
func Install(ctx context.Context, s *sandbox.Sandbox, p *Project) (*Old, error) {
	o := &Old{p: p, s: s}
	var err error
	if o.app, err = s.Volume(ctx, []sandbox.File{{Path: "package.json", Data: p.file("package.json")}, {Path: "package-lock.json", Data: p.file("package-lock.json")}}); err != nil {
		return nil, err
	}
	cache, err := s.Cache(ctx, "npm")
	if err != nil {
		return nil, err
	}
	args := []string{"npm", "ci", "--ignore-scripts", "--no-audit", "--no-fund", "--loglevel=error", "--cache=/cache", "--prefer-offline"}
	if p.Config.Build == "" {
		args = append(args, "--omit=dev")
	}
	if _, err := s.Download(ctx, sandbox.Spec{Image: sandbox.NodeImage, Args: args, Dir: "/app", Memory: "1g",
		Volumes: map[string]string{"/app": o.app, "/cache": cache}, Write: []string{"/app", "/cache"}}); err != nil {
		return nil, fmt.Errorf("install the packages: %w", err)
	}
	if err := s.Add(ctx, o.app, p.Files); err != nil {
		return nil, err
	}
	if p.Config.Build != "" {
		if _, err := s.Run(ctx, sandbox.Spec{Image: sandbox.NodeImage, Args: []string{"npm", "run", p.Config.Build}, Dir: "/app", Memory: "1g", Env: buildEnv(p),
			Volumes: map[string]string{"/app": o.app}, Write: []string{"/app"}}); err != nil {
			return nil, fmt.Errorf("npm run %s: %w", p.Config.Build, err)
		}
	}
	if o.hook, err = s.Volume(ctx, []sandbox.File{{Path: "hook.cjs", Data: nodejs.Hook}}); err != nil {
		return nil, err
	}
	return o, s.Template(ctx, p.Schema, trace.Prepare)
}

// buildEnv holds what tools ask for although a build doesn't use it: an address
// for the database, and Prisma's program for migrations, which it would
// download from the internet.
func buildEnv(p *Project) map[string]string {
	env := maps.Clone(p.Config.Env)
	if env == nil {
		env = map[string]string{}
	}
	env[p.Config.DatabaseEnv] = "postgresql://nobody@127.0.0.1:1/none"
	env["PRISMA_SCHEMA_ENGINE_BINARY"] = "/bin/true"
	return env
}

// With starts the old service on a fresh database and stops it afterwards.
func (o *Old) With(ctx context.Context, hook bool, f func(v *sandbox.Service, db *sandbox.Database) error) (err error) {
	db, err := o.s.Database(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Drop(ctx)) }()
	env := map[string]string{"NODE_ENV": "production"}
	maps.Copy(env, o.p.Config.Env)
	env[o.p.Config.DatabaseEnv] = db.AppURL
	sp := sandbox.Spec{Image: sandbox.NodeImage, Args: o.p.Config.Start, Env: env, Dir: "/app", Volumes: map[string]string{"/app": o.app}}
	if hook {
		sp.Args = append([]string{"node", "--require", "/ferry/hook.cjs"}, sp.Args[1:]...)
		sp.Volumes["/ferry"] = o.hook
	}
	v, err := o.s.Start(ctx, sp, 30*time.Second)
	if err != nil {
		return err
	}
	defer v.Stop()
	return f(v, db)
}

// Routes lists the routes of the running service, and names its framework.
func (o *Old) Routes(ctx context.Context) (framework string, routes []nodejs.Route, err error) {
	err = o.With(ctx, true, func(v *sandbox.Service, _ *sandbox.Database) error {
		framework, routes, err = nodejs.Routes(v.URL)
		return err
	})
	if framework == "" {
		routes = o.p.Config.Routes
	}
	return framework, routes, err
}

// Reached runs the requests once and reports which code and which SQL each of
// them ran.
func (o *Old) Reached(ctx context.Context, reqs []replay.Request) (*nodejs.Coverage, map[int][]string, error) {
	c, sql := nodejs.NewCoverage(), map[int][]string{}
	err := o.With(ctx, true, func(v *sandbox.Service, _ *sandbox.Database) error {
		note := func(by int) error {
			r, err := nodejs.WhatRan(v.URL)
			c.Add(by, r)
			if err == nil {
				sql[by], err = nodejs.Queries(v.URL)
			}
			return err
		}
		if err := note(-1); err != nil {
			return err
		}
		if _, err := trace.Each(ctx, v.URL, nil, reqs, func(i int, _ trace.Step) error { return note(i) }); err != nil {
			return err
		}
		src, err := nodejs.Sources(v.URL) // at the end, as files can be loaded late
		c.Learn(src)
		return err
	})
	if m := c.Missing(); err == nil && (len(m) > 0 || len(c.Lines([]int{-1})) == 0) {
		err = fmt.Errorf("can't tell which code ran, so nothing could be proven: the source of %v is missing", m)
	}
	return c, sql, err
}

// pauses is how long the baseline waits before each of its runs.
var pauses = []time.Duration{0, 1100 * time.Millisecond, 2300 * time.Millisecond}

// Baseline records what the old service does, and learns what changes by
// itself by doing so several times.
func (o *Old) Baseline(ctx context.Context, reqs []replay.Request) (trace.Trace, []trace.Volatile, error) {
	var runs []trace.Trace
	for _, wait := range pauses {
		time.Sleep(wait)
		// Starting rows can hold the time they were made, so make them again.
		if err := o.s.Template(ctx, o.p.Schema, trace.Prepare); err != nil {
			return trace.Trace{}, nil, err
		}
		err := o.With(ctx, false, func(v *sandbox.Service, db *sandbox.Database) error {
			t, err := trace.Run(ctx, v.URL, db.Admin, reqs)
			runs = append(runs, t)
			return err
		})
		if err != nil {
			return trace.Trace{}, nil, err
		}
	}
	v, err := trace.Learn(runs)
	return runs[0], v, err
}

// Leaks lists files with secrets, found by Gitleaks without showing them.
func Leaks(ctx context.Context, s *sandbox.Sandbox, p *Project) ([]Note, error) {
	vol, err := s.Volume(ctx, p.Files)
	if err != nil {
		return nil, err
	}
	out, err := s.Run(ctx, sandbox.Spec{Image: sandbox.GitleaksImage, Volumes: map[string]string{"/src": vol}, Dir: "/src",
		Args: []string{"dir", ".", "--no-banner", "--redact", "--log-level=error", "--exit-code=0", "--report-format=json", "--report-path=-"}})
	if err != nil {
		return nil, fmt.Errorf("look for secrets: %w", err)
	}
	var found []struct {
		File, Description string
		StartLine         int
	}
	if i := strings.Index(out, "["); i < 0 || json.Unmarshal([]byte(out[i:]), &found) != nil {
		return nil, fmt.Errorf("can't read the result of the search for secrets: %.200s", out)
	}
	var notes []Note
	for _, f := range found {
		notes = append(notes, Note{fmt.Sprintf("%s:%d", strings.TrimPrefix(f.File, "./"), f.StartLine), "may hold a secret"})
	}
	slices.SortFunc(notes, func(a, b Note) int { return strings.Compare(a.Where, b.Where) })
	return slices.Compact(notes), nil
}
