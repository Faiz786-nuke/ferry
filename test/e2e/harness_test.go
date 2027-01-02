//go:build e2e

// Package e2e proves the zero-downtime claim with real processes, two
// PostgreSQL servers and a client that remembers everything it was told.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"ferry/internal/auth"
	"ferry/internal/httpapi"
	"ferry/internal/migration"
	"ferry/internal/perf"
	"ferry/internal/store"
	"ferry/internal/testpg"

	"github.com/jackc/pgx/v5/pgxpool"
)

var ctx = context.Background()

type proc struct {
	name string
	cmd  *exec.Cmd
	url  string
	log  string
}

type world struct {
	t                           *testing.T
	oldDB, newDB, ctlDB         testpg.DB
	st                          *store.Store
	project                     store.Project
	mig                         migration.Migration
	node, goOld, goNew, control *proc
	workers, proxies            []*proc
	operator, approver, proxyT  string
	dir                         string
	load                        *load
}

func root() string { d, _ := filepath.Abs("../.."); return d }

// freePort stays below the ports that systems give to outgoing connections: one
// of those could take it before the program starts, and a container starts slowly.
func freePort(t *testing.T) int {
	for range 100 {
		port := 20000 + rand.IntN(12000)
		if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			l.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

func (w *world) start(name, health string, env []string, args ...string) *proc {
	w.t.Helper()
	port := freePort(w.t)
	admin := freePort(w.t)
	p := &proc{name: name, url: fmt.Sprintf("http://127.0.0.1:%d", port), log: filepath.Join(w.dir, name+".log")}
	f, err := os.Create(p.log)
	if err != nil {
		w.t.Fatal(err)
	}
	for i := range args {
		args[i] = strings.ReplaceAll(args[i], "{port}", fmt.Sprint(port))
	}
	p.cmd = exec.Command(args[0], args[1:]...)
	p.cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), fmt.Sprintf("PORT=%d", port), fmt.Sprintf("FERRY_LISTEN=127.0.0.1:%d", port),
		fmt.Sprintf("FERRY_ADMIN_LISTEN=127.0.0.1:%d", admin)}, env...)
	p.cmd.Stdout, p.cmd.Stderr = f, f
	if err := p.cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = p.cmd.Wait(); f.Close(); close(exited) }()
	w.t.Cleanup(func() {
		_ = p.cmd.Process.Signal(syscall.SIGCONT)
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(8 * time.Second):
			_ = p.cmd.Process.Kill()
			<-exited
		}
	})
	base := p.url
	if strings.HasPrefix(health, "admin:") {
		base, health = fmt.Sprintf("http://127.0.0.1:%d", admin), health[6:]
	}
	w.eventually(15*time.Second, name+" to be ready", func() bool {
		res, err := http.Get(base + health)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == 200
	})
	return p
}

func (w *world) eventually(limit time.Duration, what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(limit); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			w.dump()
			w.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (w *world) dump() {
	if w.mig.ID != "" {
		s := w.status()
		b, _ := json.MarshalIndent(map[string]any{"phase": s.Migration.Phase, "reason": s.Migration.Reason, "next": s.Next, "obs": s.Observation, "data": s.Data, "steps": s.Steps}, "", " ")
		w.t.Logf("status: %s", b)
	}
	files, _ := filepath.Glob(w.dir + "/*.log")
	for _, f := range files {
		b, _ := os.ReadFile(f)
		var keep []string
		for _, l := range strings.Split(string(b), "\n") {
			if l != "" && !strings.Contains(l, `"msg":"request"`) {
				keep = append(keep, l)
			}
		}
		w.t.Logf("%s:\n%s", filepath.Base(f), strings.Join(keep[max(0, len(keep)-12):], "\n"))
	}
}

type options struct {
	data    bool
	workers int
	service string // the new service, orders-go by default
	image   bool   // it is a container image, not a program in bin/
	edit    func(*migration.Spec)
}

func setup(t *testing.T, o options) *world {
	t.Helper()
	t.Parallel()
	w := &world{t: t, dir: t.TempDir(), oldDB: testpg.Old.Create(t), newDB: testpg.New.Create(t), ctlDB: testpg.Old.Create(t)}
	schema, err := os.ReadFile(root() + "/examples/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	w.oldDB.Exec(t, string(schema))
	w.newDB.Exec(t, string(schema))
	w.oldDB.Exec(t, `INSERT INTO orders (customer, item, quantity, price) SELECT 'seed-'||i%50, 'item', 1, 9.99 FROM generate_series(1, 20000) i`)

	bin := root() + "/bin/"
	w.node = w.start("orders-node", "/healthz", []string{"DATABASE_URL=" + w.oldDB.DSN}, "node", root()+"/examples/orders-node/server.js")
	if o.service == "" {
		o.service = "orders-go"
	}
	candidate := func(name string, db testpg.DB) *proc {
		if !o.image {
			return w.start(name, "/healthz", []string{"ORDERS_ALLOW_FAULTS=1", "DATABASE_URL=" + db.DSN}, bin+o.service)
		}
		box := fmt.Sprintf("ferry-e2e-%s-%d", name, rand.Uint64())
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", box).Run() }) // if it doesn't stop by itself
		return w.start(name, "/healthz", []string{"HOME=" + os.Getenv("HOME"), "DOCKER_HOST=" + os.Getenv("DOCKER_HOST"), "DATABASE_URL=" + db.Internal},
			"docker", "run", "--rm", "--name", box, "--network", "ferry-test_default", "--read-only", "--cap-drop", "ALL",
			"-p", "127.0.0.1:{port}:{port}", "-e", "PORT", "-e", "DATABASE_URL", o.service)
	}
	w.goOld, w.goNew = candidate("orders-go-old-db", w.oldDB), candidate("orders-go-new-db", w.newDB)
	w.control = w.start("control", "/readyz", []string{"FERRY_DATABASE_URL=" + w.ctlDB.DSN, "FERRY_AUTO_MIGRATE=true",
		"FERRY_BASE_URL=http://localhost", "FERRY_UPSTREAM_ALLOW=127.0.0.1:*"}, bin+"ferry-control")

	if w.st, err = store.Open(ctx, w.ctlDB.DSN); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.st.Close)
	if w.project, err = w.st.CreateProject(ctx, "e2e", "a@example.com", "e2e"); err != nil {
		t.Fatal(err)
	}
	token := func(role auth.Role, owner string) string {
		s, _, err := w.st.CreateToken(ctx, w.project.ID, string(role), role, time.Hour, owner, "e2e")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	w.operator, w.approver, w.proxyT = token(auth.Operator, "a@example.com"), token(auth.Approver, "b@example.com"), token(auth.Proxy, "a@example.com")

	sec := func(s float64) migration.Duration { return migration.Duration(s * float64(time.Second)) }
	spec := migration.Spec{
		Legacy: migration.Upstream{URL: w.node.url}, Candidate: migration.Upstream{URL: w.goOld.url}, MinProxies: 2,
		Sticky: migration.Sticky{Header: "X-User"},
		Routes: []migration.Route{{Method: "GET", Path: "/orders/{id}", ReadOnly: true, CompareHeaders: []string{"Content-Type"}},
			{Method: "GET", Path: "/orders", ReadOnly: true}},
		Shadow:  migration.Shadow{MinCompared: 200, MinDuration: sec(1)},
		Canary:  migration.Canary{Steps: []int{5, 50, 100}, StepMinTime: sec(1), StepMinReqs: 20},
		Health:  migration.Health{Window: sec(3), MinRequests: 20, MaxErrorRatio: 0.02, MaxLatencyRatio: 20, LatencyFloor: sec(1)},
		Observe: sec(1),
	}
	if o.data {
		spec.Data = &migration.DataMove{SourceRef: "env:FERRY_DSN_OLD", TargetRef: "env:FERRY_DSN_NEW",
			SourceFromTargetRef: "env:FERRY_DSN_OLD_INTERNAL", TargetFromSourceRef: "env:FERRY_DSN_NEW_INTERNAL",
			CandidateURL: w.goNew.url, DiskConfirmed: true}
	}
	if o.edit != nil {
		o.edit(&spec)
	}
	if code := w.api(w.operator, "POST", "", map[string]any{"name": "orders", "spec": spec}, &w.mig); code != 201 {
		t.Fatalf("create: %d", code)
	}
	for range max(1, o.workers) {
		w.workers = append(w.workers, w.worker())
	}
	for i := range 2 {
		w.proxies = append(w.proxies, w.start(fmt.Sprint("proxy-", i), "admin:/readyz", []string{"FERRY_CONTROL_URL=" + w.control.url,
			"FERRY_TOKEN=" + w.proxyT, "FERRY_PROJECT_ID=" + w.project.ID, "FERRY_MIGRATION_ID=" + w.mig.ID}, bin+"ferry-proxy"))
	}
	w.load = newLoad(w.proxies)
	t.Cleanup(w.load.halt)
	return w
}

func (w *world) worker() *proc {
	return w.start(fmt.Sprint("worker-", len(w.workers)), "admin:/readyz", []string{"FERRY_DATABASE_URL=" + w.ctlDB.DSN,
		"FERRY_DSN_OLD=" + w.oldDB.DSN, "FERRY_DSN_NEW=" + w.newDB.DSN,
		"FERRY_DSN_OLD_INTERNAL=" + w.oldDB.Internal, "FERRY_DSN_NEW_INTERNAL=" + w.newDB.Internal}, root()+"/bin/ferry-worker")
}

func (w *world) api(token, method, path string, in, out any) int {
	w.t.Helper()
	b, _ := json.Marshal(in)
	r, _ := http.NewRequest(method, w.control.url+"/v1/projects/"+w.project.ID+"/migrations"+path, bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 400 {
		w.t.Logf("%s %s: %d %s", method, path, res.StatusCode, body)
	} else if out != nil {
		_ = json.Unmarshal(body, out)
	}
	return res.StatusCode
}

func (w *world) do(token, action string) {
	w.t.Helper()
	w.eventually(5*time.Second, action+" to be accepted", func() bool {
		var m migration.Migration
		w.api(token, "GET", "/"+w.mig.ID, nil, &m)
		return w.api(token, "POST", "/"+w.mig.ID+"/actions", map[string]any{"action": action, "version": m.Version}, nil) == 200
	})
}

// compared checks that the performance report covers the whole move.
func (w *world) compared() {
	w.t.Helper()
	var p httpapi.Performance
	w.eventually(8*time.Second, "both services to be measured", func() bool {
		return w.api(w.operator, "GET", "/"+w.mig.ID+"/performance", nil, &p) == 200 && p.Stage == perf.After && p.Change != perf.Unknown
	})
	if p.Before.Requests < 200 || p.After.Requests < 200 || p.Before.P95 <= 0 || p.After.P95 <= 0 || p.Before.PerSecond <= 0 || p.After.PerSecond <= 0 || len(p.Routes) == 0 || len(p.Timeline) < 2 {
		w.t.Errorf("incomplete performance report: %+v", p)
	}
	for _, r := range p.Routes {
		if r.Route == "" && r.Before.Requests+r.After.Requests == 0 {
			w.t.Errorf("an empty route is listed: %+v", r)
		}
	}
	if m := w.status().Migration; m.OnNewData && p.SwitchMS <= 0 {
		w.t.Error("the time of the database switch is missing")
	}
	title, detail, _ := p.Headline()
	w.t.Logf("RESULT performance: %s. %s", title, detail)
}

// differences reads what the Differences page shows.
func (w *world) differences() (d httpapi.Differences) {
	w.t.Helper()
	if code := w.api(w.operator, "GET", "/"+w.mig.ID+"/differences", nil, &d); code != 200 {
		w.t.Fatalf("differences: %d", code)
	}
	return d
}

// status reads the database directly, so it works while ferry-control is down.
// traced follows a request that waited for the switch back to who caused it.
func (w *world) traced() {
	w.t.Helper()
	base := "/" + w.mig.ID + "/requests"
	var list httpapi.Requests
	w.api(w.operator, "GET", base+"?kept=waited", nil, &list)
	if len(list.Requests) == 0 {
		w.t.Errorf("no request that waited was kept: %v", list.Counts)
		return
	}
	var one httpapi.Trail
	w.api(w.operator, "GET", base+"/"+list.Requests[0].ID, nil, &one)
	if len(one.Requests) != 1 || one.Requests[0].Cause == nil || one.Requests[0].Waited == 0 || one.Requests[0].Service != "new" {
		w.t.Errorf("the request can't be followed: %+v", one)
		return
	}
	w.t.Logf("RESULT one request:\n%s", one.Text())
}

func (w *world) status() (st httpapi.Status) {
	w.t.Helper()
	m, err := w.st.MigrationByID(ctx, w.mig.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	st.Migration = m
	st.Observation, _ = w.st.Observe(ctx, m)
	st.Next = migration.Decide(m, st.Observation, time.Now()).Reason
	st.Steps, _ = w.st.CutoverSteps(ctx, m.ID)
	if d, err := w.st.DataStatus(ctx, m.ID); err == nil {
		st.Data = &d
	}
	return st
}

func (w *world) reach(p migration.Phase, limit time.Duration) {
	w.t.Helper()
	w.eventually(limit, "phase "+string(p), func() bool { return w.status().Migration.Phase == p })
}

func (w *world) fault(p *proc, kind string) {
	w.t.Helper()
	res, err := http.Post(p.url+"/_fault", "text/plain", strings.NewReader(kind))
	if err != nil {
		w.t.Fatal(err)
	}
	res.Body.Close()
}

// load behaves like users: it creates orders, reads its own writes back and
// changes them. It never retries, so every failure a user would see is counted.
type load struct {
	client  *http.Client
	urls    []string
	stop    chan struct{}
	wg      sync.WaitGroup
	once    sync.Once
	avoid   atomic.Int64 // index+1 of a proxy that users no longer reach
	total   atomic.Int64
	slowest atomic.Int64

	mu           sync.Mutex
	acked        map[int64]string // order ID to the last confirmed status
	unsure       map[int64]bool   // a failed update may or may not have happened
	readsFailed  []string
	writesFailed []string
	wrong        []string
}

func newLoad(ps []*proc) *load {
	l := &load{stop: make(chan struct{}), acked: map[int64]string{}, unsure: map[int64]bool{},
		client: &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 100}}}
	for _, p := range ps {
		l.urls = append(l.urls, p.url)
	}
	for u := range 24 {
		l.wg.Go(func() { l.user(u) })
	}
	return l
}

func (l *load) halt() { l.once.Do(func() { close(l.stop) }); l.wg.Wait() }

func (l *load) send(user, method, path, body string) (int, []byte) {
	i := rand.IntN(len(l.urls))
	if a := int(l.avoid.Load()); a == i+1 {
		i = (i + 1) % len(l.urls)
	}
	r, _ := http.NewRequest(method, l.urls[i]+path, strings.NewReader(body))
	r.Header.Set("X-User", user)
	r.Header.Set("Content-Type", "application/json")
	start := time.Now()
	res, err := l.client.Do(r)
	l.total.Add(1)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, []byte(err.Error())
	}
	if d := int64(time.Since(start)); d > l.slowest.Load() {
		l.slowest.Store(d)
	}
	return res.StatusCode, b
}

func (l *load) note(list *[]string, f string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*list = append(*list, time.Now().Format("15:04:05.000 ")+fmt.Sprintf(f, a...))
}

func (l *load) user(u int) {
	session := rand.IntN(1e9)
	for n := 0; ; n++ {
		name := fmt.Sprint("user-", session, "-", u, "-", n%25) // 600 people in all
		select {
		case <-l.stop:
			return
		case <-time.After(time.Duration(5+rand.IntN(10)) * time.Millisecond):
		}
		code, b := l.send(name, "POST", "/orders", fmt.Sprintf(`{"customer":%q,"item":"n%d","quantity":%d,"price":"%d.50"}`, name, n, n%9+1, n))
		var o struct {
			ID     int64
			Item   string
			Status string
		}
		if code != 201 || json.Unmarshal(b, &o) != nil || o.ID == 0 {
			l.note(&l.writesFailed, "POST %d %.120s", code, b)
			continue
		}
		l.mu.Lock()
		if _, dup := l.acked[o.ID]; dup {
			l.wrong = append(l.wrong, fmt.Sprintf("order %d was given out twice", o.ID))
		}
		l.acked[o.ID] = "new"
		l.mu.Unlock()
		want := "new"
		if n%2 == 0 {
			if code, b := l.send(name, "PATCH", fmt.Sprint("/orders/", o.ID), `{"status":"paid"}`); code == 200 {
				want = "paid"
				l.mu.Lock()
				l.acked[o.ID] = want
				l.mu.Unlock()
			} else {
				l.note(&l.writesFailed, "PATCH %d %.120s", code, b)
				l.mu.Lock()
				l.unsure[o.ID] = true
				l.mu.Unlock()
				continue
			}
		}
		id := o.ID
		code, b = l.send(name, "GET", fmt.Sprint("/orders/", id), "")
		if code != 200 {
			l.note(&l.readsFailed, "GET %d %.120s", code, b)
			continue
		}
		_ = json.Unmarshal(b, &o)
		if o.ID != id || o.Status != want || o.Item != fmt.Sprint("n", n) {
			l.note(&l.wrong, "order %d should be %s: %s", id, want, b)
		}
		if n%5 == 0 {
			if code, b := l.send(name, "GET", "/orders?customer="+name, ""); code != 200 {
				l.note(&l.readsFailed, "GET list %d %.120s", code, b)
			}
		}
	}
}

// settle stops the load and checks that the live database has every confirmed
// order exactly once, with its last confirmed status.
func (w *world) settle(live testpg.DB, maxFailedWrites int) {
	w.t.Helper()
	l := w.load
	l.halt()
	db, err := pgxpool.New(ctx, live.DSN)
	if err != nil {
		w.t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(ctx, `SELECT id, status, customer||'/'||item FROM orders WHERE customer LIKE 'user-%'`)
	if err != nil {
		w.t.Fatal(err)
	}
	have, seen := map[int64]string{}, map[string]bool{}
	for rows.Next() {
		var id int64
		var status, key string
		if err := rows.Scan(&id, &status, &key); err != nil {
			w.t.Fatal(err)
		}
		if seen[key] {
			w.t.Errorf("%s was stored twice", key)
		}
		have[id], seen[key] = status, true
	}
	lost := 0
	for id, st := range l.acked {
		if got, ok := have[id]; !ok || got != st && !l.unsure[id] {
			if lost++; lost <= 5 {
				w.t.Errorf("order %d was confirmed as %s, database has %q", id, st, got)
			}
		}
	}
	if len(have) > len(l.acked)+len(l.writesFailed) {
		w.t.Errorf("%d orders stored but only %d confirmed", len(have), len(l.acked))
	}
	if len(l.readsFailed) > 0 || len(l.wrong) > 0 {
		w.t.Errorf("failed reads: %d %.600q\nwrong answers: %d %.600q", len(l.readsFailed), l.readsFailed, len(l.wrong), l.wrong)
	}
	if len(l.writesFailed) > maxFailedWrites {
		w.t.Errorf("failed writes: %d %.900q", len(l.writesFailed), l.writesFailed)
	}
	if w.t.Failed() {
		w.dump()
	}
	w.t.Logf("RESULT %d requests, %d orders confirmed, %d lost, %d failed reads, %d failed writes, slowest request %s",
		l.total.Load(), len(l.acked), lost, len(l.readsFailed), len(l.writesFailed), time.Duration(l.slowest.Load()).Round(time.Millisecond))
}
