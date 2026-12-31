// Package target knows the languages of the new service. It is the only package
// of the converter that knows about Go and Rust code.
package target

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"ferry/internal/convert/sandbox"
)

// Language is what Ferry needs to know about the language of the new service.
type Language interface {
	// Name is for people, such as "Go".
	Name() string
	// Images are needed in addition to the ones of every sandbox.
	Images() []string
	// Routes is the file where the first route goes, and Rules what a new
	// service may use.
	Routes() string
	Rules() string
	// Traps lists differences to JavaScript that often go wrong, for the
	// packages that the old service uses.
	Traps(packages []string) string

	// Skeleton writes a service without routes into an empty folder.
	Skeleton(dir, databaseEnv string) error
	// Read loads the new service and refuses changes to Ferry's own files.
	Read(dir string) ([]sandbox.File, error)
	// Test is the test that Ferry delivers. It needs testdata/ferry.json and
	// testdata/schema.sql.
	Test() Test
	// Docker returns a Dockerfile and a .dockerignore.
	Docker() (file, ignore []byte)

	// Build compiles the service. No code of the service runs in this step.
	Build(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (*Built, error)
	// BuildRace builds a version that finds data races. It returns nil if the
	// compiler has already ruled them out.
	BuildRace(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (*Built, error)
	// BuildChanged builds the service with all its deliberate changes, each of
	// them switched off.
	BuildChanged(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (*Changed, error)
	// Lint and Vulnerable return findings, or nothing.
	Lint(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (string, error)
	Vulnerable(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) (string, error)
	// BuiltSQL lists SQL that isn't fixed text.
	BuiltSQL(ctx context.Context, s *sandbox.Sandbox, files []sandbox.File) ([]string, error)
	// Silenced lists places where the code turns off a lint rule.
	Silenced(files []sandbox.File) []string
	// Places finds places of the code, "file:line", in what a service printed
	// before it ended.
	Places(logs string) []string
}

// Test is a test file, and the command that runs it.
type Test struct {
	File    string
	Data    []byte
	Command string
}

// Changed is a build that holds all deliberate changes.
type Changed struct {
	*Built
	Changes []Change
	// Refused are changes that the compiler didn't accept.
	Refused []Change
}

// The languages. The first one is the default.
var (
	Go   Language = golang{}
	Rust Language = rust{}
)

// Of finds a language by the name used in commands, "go" or "rust".
func Of(name string) (Language, error) {
	switch name {
	case "", "go":
		return Go, nil
	case "rust":
		return Rust, nil
	}
	return nil, fmt.Errorf("%q isn't a target language. Use go or rust", name)
}

// BuildError is code that doesn't compile. The message is for its author.
type BuildError struct{ Output string }

func (e *BuildError) Error() string { return "the new service doesn't build:\n" + e.Output }

// Built is a program in a volume of the sandbox.
type Built struct{ volume, image, memory string }

// Start runs the new service on a database.
func (b *Built) Start(ctx context.Context, s *sandbox.Sandbox, settings map[string]string, databaseEnv, dsn string) (*sandbox.Service, error) {
	e := maps.Clone(settings)
	if e == nil {
		e = map[string]string{}
	}
	e[databaseEnv] = dsn
	return s.Start(ctx, sandbox.Spec{Image: b.image, Args: []string{"/out/service"}, Env: e, Memory: b.memory, Volumes: map[string]string{"/out": b.volume}}, 15*time.Second)
}

func withTraps(general string, own []struct{ name, text string }, packages []string) string {
	for _, t := range own {
		if slices.Contains(packages, t.name) {
			general += "\n" + t.text
		}
	}
	return general
}

func silenced(files []sandbox.File, ending string, rule *regexp.Regexp) (out []string) {
	for _, f := range files {
		for i, l := range strings.Split(string(f.Data), "\n") {
			if strings.HasSuffix(f.Path, ending) && rule.MatchString(l) {
				out = append(out, fmt.Sprintf("%s:%d  %s", f.Path, i+1, strings.TrimSpace(l)))
			}
		}
	}
	return out
}

func places(logs string, place *regexp.Regexp) (out []string) {
	for _, m := range place.FindAllStringSubmatch(logs, -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

var settingName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// skeleton writes files into an empty folder.
func skeleton(dir, databaseEnv string, files map[string]string) error {
	if !settingName.MatchString(databaseEnv) {
		return fmt.Errorf("%q can't be the name of a setting", databaseEnv)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // source code, like any other project
		return err
	}
	if l, err := os.ReadDir(dir); err != nil || len(l) > 0 {
		return errors.Join(err, fmt.Errorf("%s isn't empty", dir))
	}
	for name, data := range files {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil { //nolint:gosec // see above
			return err
		}
		if err := os.WriteFile(file, []byte(strings.ReplaceAll(data, "{{DATABASE_ENV}}", databaseEnv)), 0o644); err != nil { //nolint:gosec // see above
			return err
		}
	}
	return nil
}

// read loads a folder, without the ones in skip.
func read(dir string, skip ...string) (files []sandbox.File, have map[string]string, err error) {
	size := 0
	have = map[string]string{}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || p != dir && slices.Contains(skip, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p) //nolint:gosec // inside the folder of the new service
		if size += len(b); size > 20<<20 || len(files) > 2000 {
			return errors.New("the new service is too large")
		}
		f := sandbox.File{Path: filepath.ToSlash(rel), Data: b}
		files, have[f.Path] = append(files, f), string(b)
		return err
	})
	return files, have, err
}
