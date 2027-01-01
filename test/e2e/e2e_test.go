//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"ferry/internal/migration"
	"ferry/internal/testpg"

	"github.com/jackc/pgx/v5/pgxpool"
)

func (w *world) toReady() {
	w.t.Helper()
	w.do(w.operator, "start")
	w.reach(migration.Ready, 60*time.Second)
}

func (w *world) approve() {
	w.t.Helper()
	w.do(w.operator, "request_cutover")
	w.do(w.approver, "approve_cutover")
}

func TestFullMove(t *testing.T) { fullMove(t, options{data: true}) }

// The service that was converted with Ferry, and the route rules that Ferry
// wrote for it, instead of the hand-written ones.
func TestConvertedMove(t *testing.T) {
	fullMove(t, options{data: true, service: "orders-converted", edit: routesFrom(t, "orders-converted")})
}

// The same with the version in Rust, as the image that Ferry's Dockerfile makes.
func TestRustMove(t *testing.T) {
	fullMove(t, options{data: true, service: "ferry-orders-rust:test", image: true, edit: routesFrom(t, "orders-rust")})
}

func routesFrom(t *testing.T, sample string) func(*migration.Spec) {
	b, err := os.ReadFile(root() + "/examples/" + sample + "/migration.json")
	if err != nil {
		t.Fatal(err)
	}
	var written migration.Spec
	if err := json.Unmarshal(b, &written); err != nil {
		t.Fatal(err)
	}
	return func(s *migration.Spec) { s.Routes = written.Routes }
}

func fullMove(t *testing.T, o options) {
	w := setup(t, o)
	w.toReady()
	w.approve()
	w.reach(migration.Observing, 20*time.Second)
	time.Sleep(1500 * time.Millisecond)
	w.do(w.approver, "finalise")
	w.reach(migration.Finalised, 10*time.Second)
	w.eventually(20*time.Second, "replication to be removed", func() bool { d := w.status().Data; return d != nil && d.Cleaned == "done" })
	time.Sleep(500 * time.Millisecond)
	w.compared()
	w.traced()
	w.settle(w.newDB, 0)
	if w.newDB.Value(t, `SELECT count(*) FROM orders WHERE customer LIKE 'seed-%'`) != "20000" {
		t.Error("existing orders are missing")
	}
	for _, s := range w.status().Steps {
		t.Logf("%-32s %4d ms  ok=%v", s.Step, s.TookMS, s.OK)
	}
}

func TestCodeOnlyMove(t *testing.T) {
	w := setup(t, options{})
	w.do(w.operator, "start")
	w.reach(migration.Observing, 40*time.Second)
	time.Sleep(1200 * time.Millisecond)
	w.do(w.approver, "finalise")
	w.compared()
	w.settle(w.oldDB, 0)
}

// A new service with only some of the routes: the rest must never reach it.
func TestPartMove(t *testing.T) {
	var strays, moved atomic.Int64
	w := setup(t, options{edit: func(s *migration.Spec) {
		u, err := url.Parse(s.Candidate.URL)
		if err != nil {
			t.Fatal(err)
		}
		to := httputil.NewSingleHostReverseProxy(u)
		part := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.URL.Path != "/orders" || r.URL.Path == "/healthz" {
				strays.Add(1)
				http.NotFound(rw, r)
				return
			}
			moved.Add(1)
			to.ServeHTTP(rw, r)
		}))
		t.Cleanup(part.Close)
		s.Candidate.URL, s.UnlistedStayOnOld = part.URL, true
		s.Routes = append(s.Routes, migration.Route{Method: "POST", Path: "/orders"},
			migration.Route{Method: "PATCH", Path: "/orders/{id}", StayOnOld: true})
	}})
	w.do(w.operator, "start")
	w.reach(migration.Observing, 40*time.Second)
	if code, body := w.load.send("someone", "GET", "/healthz", ""); code != 200 {
		t.Errorf("a request that isn't listed: %d %s", code, body)
	}
	time.Sleep(1200 * time.Millisecond)
	w.do(w.approver, "finalise")
	w.settle(w.oldDB, 0)
	if strays.Load() != 0 || moved.Load() == 0 {
		t.Errorf("the new service got %d requests it doesn't support and %d that it does", strays.Load(), moved.Load())
	}
}

func TestWrongDataIsBlocked(t *testing.T) {
	w := setup(t, options{})
	w.fault(w.goOld, "wrong-data")
	w.do(w.operator, "start")
	w.eventually(20*time.Second, "the comparison to block", func() bool { return strings.HasPrefix(w.status().Next, "blocked") })
	time.Sleep(2 * time.Second)
	if p := w.status().Migration.Phase; p != migration.ShadowPhase {
		t.Fatalf("moved to %s with wrong data", p)
	}
	if d := w.differences(); d.Mismatched == 0 || len(d.Routes) == 0 || len(d.Routes[0].Differences) == 0 {
		t.Fatalf("nothing says what differs: %+v", d)
	} else {
		t.Logf("RESULT %s", d.Text())
	}
	// After a fix, restarting the step clears the way.
	w.fault(w.goOld, "")
	time.Sleep(300 * time.Millisecond)
	w.do(w.operator, "restart_step")
	w.reach(migration.CanaryPhase, 20*time.Second)
	if d := w.differences(); d.Compared == 0 || d.Mismatched != 0 {
		t.Fatalf("the restart didn't clear the differences: %+v", d)
	}
	w.settle(w.oldDB, 0)
}

func TestFailingReadsAreHidden(t *testing.T) {
	w := setup(t, options{})
	w.do(w.operator, "start")
	w.eventually(40*time.Second, "half of the traffic", func() bool { m := w.status().Migration; return m.Phase == migration.CanaryPhase && m.Step == 1 })
	w.fault(w.goOld, "fail-reads")
	w.reach(migration.RolledBack, 10*time.Second)
	time.Sleep(500 * time.Millisecond)
	w.settle(w.oldDB, 0)
}

func TestFailingWritesRollBack(t *testing.T) {
	w := setup(t, options{})
	w.do(w.operator, "start")
	w.eventually(40*time.Second, "half of the traffic", func() bool { m := w.status().Migration; return m.Phase == migration.CanaryPhase && m.Step == 1 })
	start := time.Now()
	w.fault(w.goOld, "fail-writes")
	w.reach(migration.RolledBack, 10*time.Second)
	t.Logf("rolled back after %s", time.Since(start).Round(time.Millisecond))
	time.Sleep(200 * time.Millisecond)
	w.load.mu.Lock()
	before := len(w.load.writesFailed)
	w.load.mu.Unlock()
	time.Sleep(time.Second)
	w.settle(w.oldDB, 25) // a few users can meet a broken new service
	if after := len(w.load.writesFailed); after != before {
		t.Errorf("writes still failed after the rollback: %d then %d", before, after)
	}
	if before == 0 {
		t.Error("the fault had no effect, so this test proves nothing")
	}
}

func TestControlPlaneDown(t *testing.T) {
	w := setup(t, options{})
	w.do(w.operator, "start")
	w.reach(migration.CanaryPhase, 20*time.Second)
	_ = w.control.cmd.Process.Kill()
	time.Sleep(4 * time.Second)
	w.settle(w.oldDB, 0)
}

func TestRollbackAfterDataMove(t *testing.T) {
	w := setup(t, options{data: true})
	w.toReady()
	w.approve()
	w.reach(migration.Observing, 20*time.Second)
	time.Sleep(2 * time.Second) // orders are now being made on the new database
	w.do(w.operator, "rollback")
	w.reach(migration.RolledBack, 20*time.Second)
	time.Sleep(time.Second)
	w.settle(w.oldDB, 0)
}

// The worker dies at different moments of the switch. A standby takes over.
func TestWorkerKilledDuringSwitch(t *testing.T) {
	for _, delay := range []time.Duration{0, 25 * time.Millisecond, 60 * time.Millisecond, 120 * time.Millisecond} {
		t.Run(fmt.Sprint("after ", delay), func(t *testing.T) {
			w := setup(t, options{data: true})
			w.toReady()
			w.approve()
			for end := time.Now().Add(20 * time.Second); w.status().Migration.Hold == nil; {
				if m := w.status().Migration; time.Now().After(end) || m.Phase == migration.Observing {
					t.Fatalf("missed the switch, now in %s", m.Phase)
				}
			}
			time.Sleep(delay)
			_ = w.workers[0].cmd.Process.Kill()
			w.workers = append(w.workers, w.worker())
			w.eventually(40*time.Second, "the new worker to settle it", func() bool {
				m := w.status().Migration
				return m.Hold == nil && (m.Phase == migration.Ready || m.Phase == migration.Observing)
			})
			m := w.status().Migration
			live := w.oldDB
			if m.OnNewData {
				live = w.newDB
			}
			t.Logf("ended in %s", m.Phase)
			time.Sleep(time.Second)
			w.settle(live, 0)
		})
	}
}

func TestUnreachableProxyStopsTheSwitch(t *testing.T) {
	w := setup(t, options{data: true})
	w.toReady()
	w.load.avoid.Store(2) // users are sent elsewhere by the load balancer
	time.Sleep(500 * time.Millisecond)
	_ = w.proxies[1].cmd.Process.Signal(syscall.SIGSTOP)
	w.approve()
	w.eventually(30*time.Second, "the switch to be refused", func() bool {
		m := w.status().Migration
		return m.Phase == migration.Ready && m.RequestedBy == ""
	})
	if w.status().Migration.OnNewData {
		t.Fatal("switched without every proxy")
	}
	t.Log(w.status().Migration.Reason)
	w.settle(w.oldDB, 0)
}

func TestMain(m *testing.M) {
	if _, err := os.Stat(root() + "/bin/ferry-proxy"); err != nil {
		fmt.Println("build the programs first: make build")
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// ferry verify tests writes on two copies of the same database.
func TestVerifyCommand(t *testing.T) {
	t.Parallel()
	w := &world{t: t, dir: t.TempDir(), oldDB: testpg.Old.Create(t), newDB: testpg.New.Create(t)}
	schema, _ := os.ReadFile(root() + "/examples/schema.sql")
	w.oldDB.Exec(t, string(schema))
	w.newDB.Exec(t, string(schema))
	node := w.start("orders-node", "/healthz", []string{"DATABASE_URL=" + w.oldDB.DSN}, "node", root()+"/examples/orders-node/server.js")
	goSrv := w.start("orders-go", "/healthz", []string{"ORDERS_ALLOW_FAULTS=1", "DATABASE_URL=" + w.newDB.DSN}, root()+"/bin/orders-go")
	verify := func() (string, error) {
		c := exec.Command(root()+"/bin/ferry", "verify", "-legacy-url", node.url, "-candidate-url", goSrv.url, "-requests", root()+"/examples/requests.jsonl",
			"-spec", root()+"/examples/verify-spec.json", "-ignore-columns", "orders.created_at,orders.updated_at")
		c.Env = append(os.Environ(), "FERRY_DSN_LEGACY="+w.oldDB.DSN, "FERRY_DSN_CANDIDATE="+w.newDB.DSN)
		out, err := c.CombinedOutput()
		return string(out), err
	}
	out, err := verify()
	if err != nil || !strings.Contains(out, " 0 answered differently") || !strings.Contains(out, " 0 different") {
		t.Fatalf("the services should match: %v\n%s", err, out)
	}
	t.Log(out)
	w.fault(goSrv, "wrong-data")
	if out, err = verify(); err == nil || !strings.Contains(out, "quantity differs") {
		t.Fatalf("a planted bug was missed: %v\n%s", err, out)
	}
	w.fault(goSrv, "")
	w.newDB.Exec(t, `UPDATE orders SET item='changed' WHERE id=1`)
	if out, err = verify(); err == nil || !strings.Contains(out, "public.orders (id = 1) has different values") {
		t.Fatalf("a wrong row was missed: %v\n%s", err, out)
	}
}

// The worst moment for a worker to die: the old side is blocked for good, but
// traffic hasn't moved. A standby must open it again before proxies let go.
func TestWorkerKilledJustBeforeTheMove(t *testing.T) {
	for _, back := range []bool{false, true} {
		t.Run(map[bool]string{false: "switching", true: "rolling back"}[back], func(t *testing.T) {
			w := setup(t, options{data: true})
			w.toReady()
			from := w.oldDB
			if back {
				w.approve()
				w.reach(migration.Observing, 20*time.Second)
				from = w.newDB
			}
			w.workers = append(w.workers, w.worker()) // the standby
			// Makes the final commit slow enough to be interrupted every time.
			w.ctlDB.Exec(t, `CREATE FUNCTION slow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(1); RETURN NEW; END $$;
				CREATE TRIGGER slow BEFORE UPDATE ON migrations FOR EACH ROW WHEN (OLD.on_new_data <> NEW.on_new_data) EXECUTE FUNCTION slow()`)
			db, err := pgxpool.New(ctx, from.DSN)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if back {
				w.do(w.operator, "rollback")
			} else {
				w.approve()
			}
			for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
				blocked := false
				if h := w.status().Migration.Hold; h != nil {
					if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ferry.fence WHERE id=$1 AND expires_at IS NULL)`, h.ID).Scan(&blocked); err != nil {
						t.Fatal(err)
					}
				}
				if blocked {
					break
				}
				if time.Now().After(end) {
					t.Fatal("the switch never blocked the old side")
				}
			}
			_ = w.workers[0].cmd.Process.Kill()
			w.ctlDB.Exec(t, `DROP FUNCTION slow() CASCADE`)
			w.eventually(40*time.Second, "the standby to settle it", func() bool {
				m := w.status().Migration
				return m.Hold == nil && (m.Phase == migration.Ready || m.Phase == migration.RolledBack)
			})
			time.Sleep(time.Second)
			w.settle(w.oldDB, 0)
		})
	}
}
