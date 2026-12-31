// Package sandbox runs code that nobody has reviewed yet. It is the only
// package that starts containers. They have no internet, can't reach the
// machine that runs Docker, see no folder of the user, and have limits on
// memory, processor and processes. Files are copied in, never shared.
package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	_ "embed" // for the relay
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Images used by the sandbox.
const (
	GoImage       = "golang:1.27-alpine"
	NodeImage     = "node:24-alpine"
	PostgresImage = "postgres:17-alpine"
	GitleaksImage = "zricethezav/gitleaks:v8.30.1"
	// LintImage also has the C compiler that Go's race detector needs.
	LintImage = "golangci/golangci-lint:v2.16.0"
	RustImage = "rust:1.101-slim-bookworm"
)

const (
	label = "ferry-convert"
	user  = "65532:65532"
	// Port is where a service has to listen. It is passed as PORT.
	Port = 8080
)

//go:embed relay.js
var relay string

// Sandbox is a closed network with a database server and at most one service.
type Sandbox struct {
	id, password string
	appURL, db   string // addresses on this computer
	admin        *pgxpool.Pool
	cpus         string // each container may use at most this many processors
	mu           sync.Mutex
	n            int
}

// Spec describes one container.
type Spec struct {
	Image string
	Args  []string
	Env   map[string]string
	// Volumes maps a folder in the container to a volume. Read-only unless the
	// folder is also listed in Write.
	Volumes map[string]string
	Write   []string
	Dir     string
	Memory  string // such as "1g"; the default is 512m
	// TmpExec allows programs to run from /tmp, which compilers need.
	TmpExec bool
}

// Open starts a sandbox. Close it, or its containers keep running. More names
// images that will be needed.
func Open(ctx context.Context, more ...string) (s *Sandbox, err error) {
	s = &Sandbox{id: "ferry-convert-" + random(6), password: random(16)}
	if out, err := docker(ctx, nil, "version", "--format", "{{.Server.Version}}"); err != nil {
		return nil, fmt.Errorf("docker isn't running: %s", tail(out, 300))
	}
	if s.cpus, err = processors(ctx); err != nil {
		return nil, err
	}
	for _, img := range append([]string{NodeImage, PostgresImage, GitleaksImage}, more...) {
		if _, err := docker(ctx, nil, "image", "inspect", img); err != nil {
			return nil, fmt.Errorf("the image %s is missing; get it with: docker pull %s", img, img)
		}
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Close())
		}
	}()
	// "internal" removes the way out, and "isolated" the address of the Docker
	// machine, which an internal network would still have.
	if out, err := docker(ctx, nil, "network", "create", "--internal", "-o", "com.docker.network.bridge.gateway_mode_ipv4=isolated",
		"--label", label+"="+s.id, s.id); err != nil {
		return s, fmt.Errorf("can't make a closed network, which needs Docker 28 or later: %s", tail(out, 300))
	}
	if err := s.checkIsolated(ctx); err != nil {
		return s, err
	}
	return s, s.startServers(ctx)
}

// checkIsolated refuses to go on if Docker accepted the setting but ignored it.
func (s *Sandbox) checkIsolated(ctx context.Context) error {
	out, err := docker(ctx, nil, "network", "inspect", "-f", `{{.Internal}} {{index .Options "com.docker.network.bridge.gateway_mode_ipv4"}} {{.EnableIPv6}} {{range .IPAM.Config}}{{.Gateway}}{{end}}`, s.id)
	// Docker prints an unset gateway as nothing or as "invalid IP".
	if got := strings.TrimSpace(out); err != nil || got != "true isolated false" && got != "true isolated false invalid IP" {
		return fmt.Errorf("the sandbox network isn't closed: %s", tail(out, 300))
	}
	return nil
}

func (s *Sandbox) startServers(ctx context.Context) error {
	// PostgreSQL needs its own user and two writable folders; the rest is as strict.
	a := append([]string{"run", "-d", "--name", s.id + "-db", "--network", s.id, "--network-alias", "db"}, s.limits("1g")...)
	a = append(a, "--user", "70:70", "--tmpfs", "/var/lib/postgresql/data:rw,nosuid,nodev,noexec,uid=70,gid=70,mode=0700,size=2g",
		"--tmpfs", "/var/run/postgresql:rw,nosuid,nodev,noexec,uid=70,gid=70", "--tmpfs", "/tmp:rw,nosuid,nodev,noexec",
		"--env", "POSTGRES_PASSWORD="+s.password, PostgresImage, "postgres", "-c", "fsync=off", "-c", "full_page_writes=off", "-c", "max_connections=200")
	if out, err := docker(ctx, nil, a...); err != nil {
		return fmt.Errorf("start the database: %s", tail(out, 500))
	}
	a = append([]string{"run", "-d", "--name", s.id + "-relay", "--network", "bridge", "-p", "127.0.0.1::8080", "-p", "127.0.0.1::5432"}, s.limits("256m")...)
	a = append(a, "--user", user, NodeImage, "node", "-e", relay, fmt.Sprintf("8080:app:%d", Port), "5432:db:5432")
	if out, err := docker(ctx, nil, a...); err != nil {
		return fmt.Errorf("start the relay: %s", tail(out, 500))
	}
	if out, err := docker(ctx, nil, "network", "connect", s.id, s.id+"-relay"); err != nil {
		return fmt.Errorf("connect the relay: %s", tail(out, 500))
	}
	for port, to := range map[string]*string{"8080": &s.appURL, "5432": &s.db} {
		out, err := docker(ctx, nil, "port", s.id+"-relay", port+"/tcp")
		if err != nil {
			return fmt.Errorf("find the relay: %s", tail(out, 500))
		}
		*to, _, _ = strings.Cut(strings.TrimSpace(out), "\n")
	}
	s.appURL = "http://" + s.appURL
	var err error
	if s.admin, err = pgxpool.New(ctx, s.dsn("postgres", s.password, "postgres")); err != nil {
		return err
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		// The image starts a temporary server first, so ask through the network.
		if _, err = s.admin.Exec(ctx, "SELECT 1"); err == nil {
			break
		}
		if ctx.Err() != nil || time.Now().After(end) {
			return fmt.Errorf("the sandbox database didn't start: %w", err)
		}
	}
	_, err = s.admin.Exec(ctx, "CREATE ROLE app LOGIN PASSWORD '"+s.password+"'")
	return err
}

func (s *Sandbox) dsn(user, password, db string) string {
	return "postgres://" + user + ":" + password + "@" + s.db + "/" + db + "?sslmode=disable"
}

// Close removes everything the sandbox started.
func (s *Sandbox) Close() error {
	if s.admin != nil {
		s.admin.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var errs []error
	for _, k := range [][]string{{"ps", "-aq"}, {"network", "ls", "-q"}, {"volume", "ls", "-q"}} {
		out, err := docker(ctx, nil, append(k, "--filter", "label="+label+"="+s.id)...)
		ids := strings.Fields(out)
		if err == nil && len(ids) > 0 {
			rm := map[string][]string{"ps": {"rm", "-f", "-v"}, "network": {"network", "rm"}, "volume": {"volume", "rm", "-f"}}[k[0]]
			out, err = docker(ctx, nil, append(rm, ids...)...)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("clean up: %s", tail(out, 300)))
		}
	}
	return errors.Join(errs...)
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

func (s *Sandbox) next(kind string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	return fmt.Sprintf("%s-%s-%d", s.id, kind, s.n)
}

// processors is how many a container may use: 4, or all if Docker has fewer,
// because it refuses to start a container that asks for more than there are.
func processors(ctx context.Context) (string, error) {
	out, err := docker(ctx, nil, "info", "--format", "{{.NCPU}}")
	n, bad := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || bad != nil || n < 1 {
		return "", fmt.Errorf("can't tell how many processors Docker has: %s", tail(out, 300))
	}
	return strconv.Itoa(min(n, 4)), nil
}

// limits are the restrictions that every container gets.
func (s *Sandbox) limits(memory string) []string {
	return []string{"--label", label + "=" + s.id, "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "512", "--memory", memory, "--memory-swap", memory, "--cpus", s.cpus, "--ulimit", "core=0", "--init",
		"--log-driver", "local", "--log-opt", "max-size=5m", "--log-opt", "max-file=1", "--log-opt", "compress=false", "--pull", "never"}
}

func (s *Sandbox) args(name string, sp Spec) []string {
	if sp.Memory == "" {
		sp.Memory = "512m"
	}
	tmp := "/tmp:rw,nosuid,nodev,mode=1777,size=1g"
	if !sp.TmpExec {
		tmp += ",noexec"
	}
	a := append([]string{"--name", name, "--user", user, "--tmpfs", tmp, "--env", "HOME=/tmp"}, s.limits(sp.Memory)...)
	for k, v := range sp.Env {
		a = append(a, "--env", k+"="+v)
	}
	for dir, vol := range sp.Volumes {
		m := "type=volume,source=" + vol + ",target=" + dir
		ro := true
		for _, w := range sp.Write {
			ro = ro && w != dir
		}
		if ro {
			m += ",readonly"
		}
		a = append(a, "--mount", m)
	}
	if sp.Dir != "" {
		a = append(a, "--workdir", sp.Dir)
	}
	return append(append(a, sp.Image), sp.Args...)
}

// Run runs a command to its end, without any network. A command that fails
// returns its output and an *ExitError.
func (s *Sandbox) Run(ctx context.Context, sp Spec) (string, error) { return s.run(ctx, "none", sp) }

// Download runs a command with internet access, to fetch dependencies. Never
// give it generated code: only package managers with a fixed list.
func (s *Sandbox) Download(ctx context.Context, sp Spec) (string, error) {
	return s.run(ctx, "bridge", sp)
}

func (s *Sandbox) run(ctx context.Context, network string, sp Spec) (string, error) {
	name := s.next("run")
	out, err := docker(ctx, nil, append([]string{"run", "--rm", "--network", network}, s.args(name, sp)...)...)
	if ctx.Err() != nil { // the client is gone, the container isn't
		s.remove(name)
		return out, fmt.Errorf("stopped: %w", ctx.Err())
	}
	return out, err
}

func (s *Sandbox) remove(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _ = docker(ctx, nil, "rm", "-f", "-v", name)
}

// ExitError is a command that ran and failed.
type ExitError struct {
	Code   int
	Output string
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("exit code %d: %s", e.Code, tail(e.Output, 2000))
}

func tail(s string, n int) string {
	if s = strings.TrimSpace(s); len(s) > n {
		return "..." + strings.ToValidUTF8(s[len(s)-n:], "")
	}
	return s
}

// limited drops what is too much, so that a program that prints without end
// can't fill the memory of this computer. The buffer isn't embedded, because
// copying would then use its ReadFrom method and skip the limit.
type limited struct {
	buf  bytes.Buffer
	left int
}

func (l *limited) Write(p []byte) (int, error) {
	n := min(len(p), l.left)
	l.left -= n
	l.buf.Write(p[:n])
	return len(p), nil
}

func docker(ctx context.Context, in io.Reader, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // no shell; the arguments are built here
	out := &limited{left: 4 << 20}
	c.Stdin, c.Stdout, c.Stderr = in, out, out
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.buf.String(), &ExitError{ee.ExitCode(), out.buf.String()}
	}
	return out.buf.String(), err
}

// File is copied into a volume.
type File struct {
	Path string
	Data []byte
}

// Volume makes a volume with these files. It is removed with the sandbox.
func (s *Sandbox) Volume(ctx context.Context, files []File) (string, error) {
	name := s.next("vol")
	if out, err := docker(ctx, nil, "volume", "create", "--label", label+"="+s.id, name); err != nil {
		return "", fmt.Errorf("make a volume: %s", tail(out, 300))
	}
	return name, s.fill(ctx, name, files)
}

// Add copies more files into a volume.
func (s *Sandbox) Add(ctx context.Context, volume string, files []File) error {
	return s.fill(ctx, volume, files)
}

// Cache makes a volume that stays for later runs, for downloads and build
// results. Only steps that don't run generated code may write to it.
func (s *Sandbox) Cache(ctx context.Context, kind string) (string, error) {
	name := "ferry-convert-cache-" + kind
	if out, err := docker(ctx, nil, "volume", "create", "--label", label+"-cache=1", name); err != nil {
		return "", fmt.Errorf("make a cache: %s", tail(out, 300))
	}
	return name, s.fill(ctx, name, nil)
}

func (s *Sandbox) fill(ctx context.Context, volume string, files []File) error {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	dirs := map[string]bool{}
	var dir func(d string) error
	dir = func(d string) error {
		if dirs[d] {
			return nil
		}
		dirs[d] = true
		if d != "." {
			if err := dir(path.Dir(d)); err != nil {
				return err
			}
		}
		return w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755, Uid: 65532, Gid: 65532})
	}
	if err := dir("."); err != nil {
		return err
	}
	for _, f := range files {
		p := path.Clean(f.Path)
		if path.IsAbs(p) || p == "." || p == ".." || strings.HasPrefix(p, "../") {
			return fmt.Errorf("%q is outside the project", f.Path)
		}
		if err := dir(path.Dir(p)); err != nil {
			return err
		}
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: p, Mode: 0o644, Size: int64(len(f.Data)), Uid: 65532, Gid: 65532}); err != nil {
			return err
		}
		if _, err := w.Write(f.Data); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	// This container runs nothing but tar on an archive made above.
	a := append([]string{"run", "--rm", "-i", "--name", s.next("copy"), "--network", "none"}, s.limits("256m")...)
	a = append(a, "--user", "0:0", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER",
		"--mount", "type=volume,source="+volume+",target=/x", NodeImage, "tar", "-xf", "-", "-C", "/x")
	if out, err := docker(ctx, &b, a...); err != nil {
		return fmt.Errorf("copy files into the sandbox: %s", tail(out, 500))
	}
	return nil
}

// Template prepares a database that later runs start from. The SQL runs with
// the rights of the service, not of an administrator.
func (s *Sandbox) Template(ctx context.Context, sql []byte, prepare func(context.Context, *pgxpool.Pool) error) error {
	for _, q := range []string{"DROP DATABASE IF EXISTS base WITH (FORCE)", "CREATE DATABASE base OWNER app"} {
		if _, err := s.admin.Exec(ctx, q); err != nil {
			return err
		}
	}
	out, err := docker(ctx, bytes.NewReader(sql), "exec", "-i", "-e", "PGPASSWORD="+s.password, s.id+"-db",
		"psql", "-X", "-q", "-h", "127.0.0.1", "-U", "app", "-d", "base", "-v", "ON_ERROR_STOP=1", "--single-transaction")
	if err != nil {
		return fmt.Errorf("the schema can't be loaded; if it comes from pg_dump, use --no-owner --no-privileges: %s", tail(out, 1000))
	}
	db, err := pgxpool.New(ctx, s.dsn("postgres", s.password, "base"))
	if err != nil {
		return err
	}
	defer db.Close()
	return prepare(ctx, db)
}

// Database is a fresh copy of the template.
type Database struct {
	// Admin sees everything and is for Ferry. AppURL is for the service.
	Admin  *pgxpool.Pool
	AppURL string
	name   string
	s      *Sandbox
}

// Database makes a fresh copy of the template.
func (s *Sandbox) Database(ctx context.Context) (*Database, error) {
	name := "run_" + random(6)
	if _, err := s.admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE base OWNER app"); err != nil {
		return nil, err
	}
	db, err := pgxpool.New(ctx, s.dsn("postgres", s.password, name))
	if err != nil {
		return nil, err
	}
	return &Database{Admin: db, AppURL: "postgres://app:" + s.password + "@db:5432/" + name + "?sslmode=disable", name: name, s: s}, nil
}

// Drop removes the copy.
func (d *Database) Drop(ctx context.Context) error {
	d.Admin.Close()
	_, err := d.s.admin.Exec(ctx, "DROP DATABASE IF EXISTS "+d.name+" WITH (FORCE)")
	return err
}

// Break makes the database refuse the service, and Repair lets it in again.
func (d *Database) Break(ctx context.Context) error {
	if _, err := d.s.admin.Exec(ctx, "ALTER ROLE app NOLOGIN"); err != nil {
		return err
	}
	_, err := d.s.admin.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = 'app'")
	return err
}

// Repair undoes Break.
func (d *Database) Repair(ctx context.Context) error {
	_, err := d.s.admin.Exec(ctx, "ALTER ROLE app LOGIN")
	return err
}

// Service is a running container that answers HTTP requests.
type Service struct {
	// URL reaches the service from this computer.
	URL  string
	name string
	s    *Sandbox
}

// StartError is a service that never answered.
type StartError struct{ Reason string }

func (e *StartError) Error() string { return e.Reason }

// Start runs a service and waits until it answers. There can be one at a time.
func (s *Sandbox) Start(ctx context.Context, sp Spec, wait time.Duration) (*Service, error) {
	v := &Service{URL: s.appURL, name: s.id + "-app", s: s}
	env := map[string]string{"PORT": fmt.Sprint(Port)}
	for k, val := range sp.Env {
		env[k] = val
	}
	sp.Env = env
	if out, err := docker(ctx, nil, append([]string{"run", "-d", "--network", s.id, "--network-alias", "app"}, s.args(v.name, sp)...)...); err != nil {
		v.Stop()
		return nil, fmt.Errorf("start the service: %s", tail(out, 500))
	}
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	for end := time.Now().Add(wait); ; {
		// Any answer will do. OPTIONS * is about the server, so no route runs.
		r, err := http.NewRequestWithContext(ctx, http.MethodOptions, v.URL, nil)
		if err != nil {
			v.Stop()
			return nil, err
		}
		r.URL.Path = "*"
		if res, err := client.Do(r); err == nil {
			_ = res.Body.Close()
			return v, nil
		}
		out, _ := docker(ctx, nil, "inspect", "-f", "{{.State.Running}} {{.State.OOMKilled}}", v.name)
		why := ""
		switch f := strings.Fields(out); {
		case ctx.Err() != nil:
			why = "was stopped"
		case len(f) == 2 && f[1] == "true":
			why = "used too much memory"
		case len(f) == 2 && f[0] == "false":
			why = "ended right away"
		case time.Now().After(end):
			why = fmt.Sprintf("didn't answer on the port in PORT within %s", wait)
		}
		if why != "" {
			logs := v.Logs()
			v.Stop()
			return nil, &StartError{fmt.Sprintf("the service %s. Its output: %s", why, tail(logs, 2000))}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Logs returns what the service printed.
func (v *Service) Logs() string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, _ := docker(ctx, nil, "logs", v.name)
	return out
}

// Stopped says how the service ended, or "" while it runs. An error means that
// nobody knows, which is not the same as a service that stopped.
func (v *Service) Stopped(ctx context.Context) (string, error) {
	out, err := docker(ctx, nil, "inspect", "-f", "{{.State.Running}} {{.State.OOMKilled}} {{.State.ExitCode}}", v.name)
	if err != nil {
		return "", errors.Join(err, ctx.Err())
	}
	f := strings.Fields(out)
	switch {
	case len(f) != 3:
		return "", fmt.Errorf("unknown state of the service: %q", out)
	case f[0] == "true":
		return "", nil
	case f[1] == "true":
		return "used too much memory", nil
	}
	return "ended with exit code " + f[2], nil
}

// PeakMemory is the most memory the service has used, in bytes.
func (v *Service) PeakMemory(ctx context.Context) (n int64, err error) {
	out, err := docker(ctx, nil, "exec", v.name, "cat", "/sys/fs/cgroup/memory.peak")
	if err != nil {
		return 0, err
	}
	_, err = fmt.Sscan(out, &n)
	return n, err
}

// Signal asks the service to stop and reports whether it did so in time.
func (v *Service) Signal(ctx context.Context, wait time.Duration) (clean bool) {
	if _, err := docker(ctx, nil, "kill", "-s", "TERM", v.name); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	out, err := docker(ctx, nil, "wait", v.name)
	return err == nil && strings.TrimSpace(out) == "0"
}

// Stop ends the service at once.
func (v *Service) Stop() { v.s.remove(v.name) }
