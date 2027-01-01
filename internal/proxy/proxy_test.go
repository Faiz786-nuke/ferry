package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ferry/internal/migration"
	"ferry/internal/perf"
	"ferry/internal/routing"
	"ferry/internal/store"
	"ferry/internal/trail"
)

type world struct {
	*httptest.Server
	t                *testing.T
	p                *Proxy
	old, new         atomic.Pointer[http.HandlerFunc]
	oldHits, newHits atomic.Int64
	oldSrv, newSrv   *httptest.Server
	cfg              routing.Config
}

func ptr(h http.HandlerFunc) *http.HandlerFunc { return &h }

func setup(t *testing.T, weight, shadow int) *world {
	t.Parallel()
	w := &world{t: t}
	w.old.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, `{"from":"x"}`) }))
	w.new.Store(w.old.Load())
	w.oldSrv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { w.oldHits.Add(1); (*w.old.Load())(rw, r) }))
	w.newSrv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { w.newHits.Add(1); (*w.new.Load())(rw, r) }))
	w.p = New(Options{Log: slog.New(slog.DiscardHandler)})
	w.cfg = routing.Config{MigrationID: "m", Version: 1, LegacyURL: w.oldSrv.URL, CandidateURL: w.newSrv.URL, Weight: weight,
		ShadowPercent: shadow, Fallback: true,
		Routes: []migration.Route{{Method: "GET", Path: "/read/{x...}", ReadOnly: true, IgnoreFields: []string{"at"}},
			{Method: "POST", Path: "/safe", IdempotencyHeader: "Idempotency-Key"}},
		Breaker: routing.Breaker{Window: time.Minute, MinRequests: 1000, MaxErrorRatio: 0.1}}
	w.p.Apply(w.cfg)
	w.Server = httptest.NewServer(w.p)
	t.Cleanup(func() { w.Close(); w.p.Close(); w.oldSrv.Close(); w.newSrv.Close() })
	return w
}

func (w *world) update(f func(*routing.Config)) { w.cfg.Version++; f(&w.cfg); w.p.Apply(w.cfg) }

func (w *world) send(method, path, body string, hdr ...string) (int, string) {
	w.t.Helper()
	r, _ := http.NewRequest(method, w.URL+path, strings.NewReader(body))
	for i := 0; i < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		w.t.Error(err)
		return 0, ""
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func fail(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", 500) }

// hangUp accepts the request and then drops the connection.
func hangUp(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	c, _, _ := w.(http.Hijacker).Hijack()
	_ = c.Close()
}

func TestReadsSurviveABrokenNewService(t *testing.T) {
	w := setup(t, 100, 0)
	partial := func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Length", "100")
		fmt.Fprint(rw, "half")
	}
	for name, h := range map[string]http.HandlerFunc{"500": fail, "hang up": hangUp, "cut off body": partial} {
		w.new.Store(ptr(h))
		if code, body := w.send("GET", "/read/1", ""); code != 200 || body != `{"from":"x"}` {
			t.Errorf("%s: user saw %d %q", name, code, body)
		}
	}
	w.newSrv.Close()
	if code, _ := w.send("GET", "/read/1", ""); code != 200 {
		t.Errorf("service down: user saw %d", code)
	}
}

func TestWritesAreNeverSentTwice(t *testing.T) {
	w := setup(t, 100, 100)
	for name, h := range map[string]http.HandlerFunc{"500": fail, "hang up": hangUp} {
		w.new.Store(ptr(h))
		w.oldHits.Store(0)
		w.newHits.Store(0)
		if code, _ := w.send("POST", "/write", "x"); code < 500 {
			t.Errorf("%s: got %d", name, code)
		}
		if o, n := w.oldHits.Load(), w.newHits.Load(); o != 0 || n != 1 {
			t.Errorf("%s: write reached old %d and new %d times", name, o, n)
		}
	}
	// With an idempotency key, the services can recognise a repeat.
	var got string
	w.old.Store(ptr(func(rw http.ResponseWriter, r *http.Request) { b, _ := io.ReadAll(r.Body); got = string(b) }))
	if code, _ := w.send("POST", "/safe", "payload", "Idempotency-Key", "1"); code != 200 || got != "payload" {
		t.Errorf("idempotent write: %d, old service got %q", code, got)
	}
	if code, _ := w.send("POST", "/safe", "payload"); code < 500 {
		t.Errorf("write without its key was retried: %d", code)
	}
	// Nothing was received by a closed port, so trying the old service is safe.
	w.newSrv.Close()
	got = ""
	if code, _ := w.send("POST", "/write", "body"); code != 200 || got != "body" {
		t.Errorf("unreachable service: %d, old service got %q", code, got)
	}
}

func TestNoFallbackAfterDataMove(t *testing.T) {
	w := setup(t, 100, 0)
	w.update(func(c *routing.Config) { c.Fallback = false })
	w.newSrv.Close()
	if code, _ := w.send("GET", "/read/1", ""); code != 502 || w.oldHits.Load() != 0 {
		t.Fatalf("got %d with %d requests to the outdated service", code, w.oldHits.Load())
	}
}

func TestWritesAreNeverMirrored(t *testing.T) {
	w := setup(t, 0, 100)
	for _, c := range [][2]string{{"POST", "/read/1"}, {"POST", "/write"}, {"GET", "/not-listed"}, {"DELETE", "/read/1"}} {
		w.send(c[0], c[1], "x")
	}
	w.send("GET", "/read/1", "")
	wait(t, func() bool { return w.newHits.Load() > 0 })
	time.Sleep(200 * time.Millisecond)
	if n := w.newHits.Load(); n != 1 {
		t.Fatalf("new service got %d requests, want only the read", n)
	}
}

func wait(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out")
		}
	}
}

func TestComparison(t *testing.T) {
	w := setup(t, 0, 100)
	var n atomic.Int64
	w.old.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprintf(rw, `{"v":1,"at":%d}`, n.Add(1)) }))
	w.new.Store(w.old.Load())
	counts := func() (int64, int64) {
		w.p.stats.mu.Lock()
		defer w.p.stats.mu.Unlock()
		return w.p.stats.compared, w.p.stats.mismatched
	}
	w.send("GET", "/read/1", "")
	wait(t, func() bool { c, _ := counts(); return c == 1 })
	if _, bad := counts(); bad != 0 {
		t.Fatal("ignored field counted as a difference")
	}
	// A change between the two reads isn't a difference between the services.
	var v atomic.Int64
	w.old.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprintf(rw, `{"v":%d}`, v.Load()); v.Store(1) }))
	w.new.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprintf(rw, `{"v":%d}`, v.Load()) }))
	w.send("GET", "/read/1", "")
	wait(t, func() bool { c, _ := counts(); return c == 2 })
	if _, bad := counts(); bad != 0 {
		t.Fatal("a concurrent change counted as a difference")
	}
	w.new.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, `{"v":"1"}`) }))
	w.send("GET", "/read/1", "")
	wait(t, func() bool { c, _ := counts(); return c == 3 })
	if _, bad := counts(); bad != 1 {
		t.Fatal("a real difference was missed")
	}
	var r store.Report
	w.p.stats.take(&r)
	if len(r.Answers) != 0 {
		t.Fatal("explained without being asked", r.Answers)
	}
	w.update(func(c *routing.Config) { c.Explain = true })
	w.send("GET", "/read/1", "")
	wait(t, func() bool { c, _ := counts(); return c == 1 })
	w.p.stats.take(&r)
	if len(r.Answers) != 1 || r.Answers[0].Compared != 1 || r.Answers[0].Mismatched != 1 || r.Answers[0].Kinds["v differs"] != 1 {
		t.Fatalf("%+v", r.Answers)
	}
}

func TestRoutesThatStay(t *testing.T) {
	for _, weight := range []int{0, 50, 100} {
		t.Run(fmt.Sprint(weight), func(t *testing.T) {
			w := setup(t, weight, 100)
			w.update(func(c *routing.Config) {
				c.UnlistedStayOnOld = true
				c.Routes = append([]migration.Route{{Method: "GET", Path: "/read/kept", ReadOnly: true, StayOnOld: true}}, c.Routes...)
			})
			w.old.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, "old") }))
			w.new.Store(ptr(fail))
			for i := range 100 { // enough users to reach both sides at 50%
				for _, c := range [][2]string{{"GET", "/read/kept"}, {"POST", "/write"}, {"GET", "/not-listed"}, {"HEAD", "/read/1"}} {
					if code, body := w.send(c[0], c[1], "x", "X-User", fmt.Sprint(i)); code != 200 || (c[0] != "HEAD" && body != "old") {
						t.Fatalf("%s %s: %d %q", c[0], c[1], code, body)
					}
				}
			}
			time.Sleep(50 * time.Millisecond)
			if n := w.newHits.Load(); n != 0 {
				t.Errorf("the new service got %d requests for routes that stay", n)
			}
			w.p.stats.mu.Lock()
			n := w.p.stats.legacy.reqs
			w.p.stats.mu.Unlock()
			if n != 0 {
				t.Errorf("%d results of routes that stay count in the health comparison", n)
			}
		})
	}
	w := setup(t, 100, 0) // the other routes still move
	w.update(func(c *routing.Config) { c.UnlistedStayOnOld = true })
	w.new.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, "new") }))
	if _, body := w.send("GET", "/read/1", ""); body != "new" {
		t.Errorf("a listed route didn't move: %q", body)
	}
}

func TestBreakerStopsWriteFailures(t *testing.T) {
	w := setup(t, 100, 0)
	w.update(func(c *routing.Config) { c.Breaker.MaxErrorRatio = .01 })
	w.new.Store(ptr(fail))
	failed := 0
	for range 50 {
		if code, _ := w.send("POST", "/write", "x"); code >= 500 {
			failed++
		}
	}
	if failed != 4 {
		t.Fatalf("%d writes failed, want 4", failed)
	}
	var r store.Report
	if w.p.stats.take(&r); !r.BreakerOpen || r.BreakerRun != (migration.Count{Requests: 4, Errors: 4}) {
		t.Fatalf("reported %+v", r)
	}
	w.update(func(c *routing.Config) { c.Weight = 50 })
	if !w.p.stats.isOpen() {
		t.Fatal("a normal update must not close the breaker")
	}
	w.update(func(c *routing.Config) { c.Weight = 0 })
	if w.p.stats.isOpen() {
		t.Fatal("a rollback should close the breaker")
	}
}

func TestStickyUsersStayPut(t *testing.T) {
	w := setup(t, 30, 0)
	w.update(func(c *routing.Config) { c.Sticky.Header = "X-User" })
	w.old.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, "old") }))
	w.new.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, "new") }))
	onNew := map[string]bool{}
	for i := range 200 {
		u := fmt.Sprint("u", i)
		_, a := w.send("GET", "/x", "", "X-User", u)
		_, b := w.send("GET", "/x", "", "X-User", u)
		if a != b {
			t.Fatalf("%s moved between services", u)
		}
		onNew[u] = a == "new"
	}
	w.update(func(c *routing.Config) { c.Weight = 60 })
	for u, was := range onNew {
		if _, a := w.send("GET", "/x", "", "X-User", u); was && a != "new" {
			t.Fatalf("%s went back when the share grew", u)
		}
	}
}

// The central safety property: after a proxy says "drained", no request is
// running, and after the switch none reaches the old side.
func TestHoldUnderLoad(t *testing.T) {
	w := setup(t, 0, 0)
	var running, afterDrain atomic.Int64
	var drained atomic.Bool
	w.old.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) {
		running.Add(1)
		if drained.Load() {
			afterDrain.Add(1)
		}
		time.Sleep(3 * time.Millisecond)
		running.Add(-1)
	}))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var failed, total atomic.Int64
	for range 40 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if code, _ := w.send("POST", "/write", "x"); code != 200 {
					failed.Add(1)
				}
				total.Add(1)
			}
		})
	}
	for i := range 10 {
		time.Sleep(20 * time.Millisecond)
		w.update(func(c *routing.Config) {
			c.Hold = &migration.Hold{ID: fmt.Sprint(i), Limit: migration.Duration(3 * time.Second)}
		})
		wait(t, func() bool { _, _, s := w.p.gate.current(); return s == "drained" })
		if n := running.Load(); n != 0 {
			t.Fatalf("%d requests running after drain", n)
		}
		drained.Store(true)
		time.Sleep(10 * time.Millisecond)
		if i == 9 {
			w.update(func(c *routing.Config) { c.Hold, c.Weight, c.Fallback = nil, 100, false })
			break
		}
		drained.Store(false)
		w.update(func(c *routing.Config) { c.Hold = nil })
	}
	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
	if failed.Load() != 0 || afterDrain.Load() != 0 || w.newHits.Load() == 0 {
		t.Fatalf("%d of %d failed, %d reached the old side after drain, %d reached the new side", failed.Load(), total.Load(), afterDrain.Load(), w.newHits.Load())
	}
}

func TestHoldExpiresOnItsOwn(t *testing.T) {
	w := setup(t, 0, 0)
	w.update(func(c *routing.Config) {
		c.Hold = &migration.Hold{ID: "h", Limit: migration.Duration(200 * time.Millisecond)}
	})
	start := time.Now()
	if code, _ := w.send("GET", "/x", ""); code != 200 {
		t.Fatal(code)
	}
	if d := time.Since(start); d < 150*time.Millisecond || d > time.Second {
		t.Fatalf("held for %s", d)
	}
	if _, _, s := w.p.gate.current(); s != "expired" {
		t.Fatalf("state %q", s)
	}
}

func TestOldConfigIsIgnored(t *testing.T) {
	w := setup(t, 100, 0)
	stale := w.cfg
	w.update(func(c *routing.Config) { c.Weight = 0 })
	w.p.Apply(stale)
	w.send("GET", "/x", "")
	if w.newHits.Load() != 0 {
		t.Fatal("an older config was applied")
	}
}

func TestAgentSurvivesControlOutage(t *testing.T) {
	w := setup(t, 0, 0)
	var reports, down atomic.Int64
	ctl := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if down.Load() == 1 {
			http.Error(rw, "down", http.StatusServiceUnavailable)
			return
		}
		if r.Method == "POST" {
			reports.Add(1)
			return
		}
		fmt.Fprintf(rw, `{"migration_id":"m","version":7,"legacy_url":%q,"candidate_url":%q,"weight":100}`, w.oldSrv.URL, w.newSrv.URL)
		time.Sleep(20 * time.Millisecond)
	}))
	defer ctl.Close()
	cache := t.TempDir() + "/c/config.json"
	agent := func(p *Proxy) context.CancelFunc {
		ctx, cancel := context.WithCancel(context.Background())
		a := &Agent{Proxy: p, ControlURL: ctl.URL, Token: "t", Project: "p", Migration: "m", ProxyID: "x", CacheFile: cache, Client: ctl.Client()}
		go a.Run(ctx)
		return cancel
	}
	stop := agent(w.p)
	wait(t, func() bool { c, _, _ := w.p.gate.current(); return c.Version == 7 && reports.Load() > 0 })
	down.Store(1)
	if code, _ := w.send("GET", "/x", ""); code != 200 || w.newHits.Load() != 1 {
		t.Fatal("traffic stopped with the control plane")
	}
	stop()
	fresh := New(Options{Log: slog.New(slog.DiscardHandler)})
	defer fresh.Close()
	defer agent(fresh)()
	wait(t, fresh.Ready)
}

func TestHistogramMatchesStore(t *testing.T) {
	var s sideStats
	s.add(true, time.Hour)
	if c := s.take(); len(c.Hist) != len(store.Buckets)+1 || c.Hist[len(store.Buckets)] != 1 {
		t.Fatal(c)
	}
}

func TestNewStepForgetsOldResults(t *testing.T) {
	w := setup(t, 0, 100)
	old := w.cfg
	w.p.stats.comparison(&old, &migration.Route{}, []string{"body differs"})
	w.p.stats.record(&old, &migration.Route{}, false, false, time.Millisecond)
	w.update(func(c *routing.Config) { c.StepVersion = c.Version })
	w.p.stats.comparison(&old, &migration.Route{}, []string{"body differs"}) // a comparison that was still running
	w.p.stats.record(&old, &migration.Route{}, false, false, time.Millisecond)
	var r store.Report
	w.p.stats.take(&r)
	if r.Compared != 0 || r.Legacy.Requests != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestPerformanceIsMeasuredByRouteAndStage(t *testing.T) {
	w := setup(t, 0, 0)
	w.send("GET", "/read/1", "") // an older control plane doesn't ask for it
	if rows := w.p.stats.takePerformance(); len(rows) != 0 {
		t.Fatalf("measured without being asked: %+v", rows)
	}
	w.update(func(c *routing.Config) { c.Measure = perf.Before })
	w.send("GET", "/read/1", "")
	w.send("GET", "/read/2", "")
	w.send("GET", "/elsewhere", "")
	w.update(func(c *routing.Config) { c.Measure, c.Weight, c.Fallback = perf.During, 100, false })
	w.new.Store(ptr(fail))
	w.send("GET", "/read/1", "")
	got := map[string]perf.Results{}
	for _, r := range w.p.stats.takePerformance() {
		if !r.Valid() {
			t.Errorf("%+v doesn't add up", r)
		}
		got[fmt.Sprint(r.Stage, "|", r.Route, "|", r.New)] = r.Results
	}
	if len(got) != 3 || got["before|GET /read/{x...}|false"].Requests != 2 || got["before||false"].Requests != 1 ||
		got["during|GET /read/{x...}|true"].Errors != 1 {
		t.Fatalf("%+v", got)
	}
	if rows := w.p.stats.takePerformance(); len(rows) != 0 {
		t.Fatal("the same results twice")
	}
}

// Results wait for a control plane that is away, and one that refuses them
// doesn't stop the later ones.
func TestPerformanceIsDeliveredOnce(t *testing.T) {
	w := setup(t, 0, 0)
	w.update(func(c *routing.Config) { c.Measure = perf.Before })
	var answer atomic.Int64
	var got []perf.Message
	ctl := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var m perf.Message
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil || !strings.HasSuffix(r.URL.Path, "/proxy/performance") {
			t.Errorf("%s: %v", r.URL, err)
		}
		if rw.WriteHeader(int(answer.Load())); answer.Load() == 204 {
			got = append(got, m)
		}
	}))
	defer ctl.Close()
	a := &Agent{Proxy: w.p, ControlURL: ctl.URL, Token: "t", Project: "p", Migration: "m", ProxyID: "x", Client: ctl.Client()}
	a.measured = time.Now().Add(-time.Minute)
	step := func(status int64) {
		answer.Store(status)
		w.send("GET", "/read/1", "")
		a.measure(t.Context(), true)
	}
	step(503)
	step(429)
	if len(a.unsent) != 2 {
		t.Fatalf("%d waiting", len(a.unsent))
	}
	step(204)
	step(400)
	step(204)
	if len(a.unsent) != 0 || len(got) != 4 || got[0].Seq >= got[1].Seq || got[0].Seconds < 59 || got[3].Rows[0].Requests != 1 {
		t.Fatalf("%d waiting, delivered %+v", len(a.unsent), got)
	}
}

// A request that went wrong can be followed afterwards, and the ID that the
// user sees is the same everywhere.
func TestRequestsWorthALookAreKept(t *testing.T) {
	w := setup(t, 100, 0)
	kept := func(want string) trail.Record {
		t.Helper()
		var found trail.Record
		wait(t, func() bool {
			for _, r := range w.p.trails.take() {
				if r.Kept == want {
					found = r
				}
			}
			return found.ID != ""
		})
		if !found.Valid(w.cfg.Routes) {
			t.Errorf("the control plane would refuse %+v", found)
		}
		return found
	}
	w.send("GET", "/read/secret-name", "")
	r := kept(trail.Slowest)
	if r.Route != "/read/{x...}" || r.Version != 1 || r.Service != "new" || r.Why != trail.Everyone || len(r.Tries) != 1 || r.Tries[0].Took > r.Took {
		t.Errorf("%+v", r)
	}
	if b, _ := json.Marshal(r); strings.Contains(string(b), "secret-name") {
		t.Errorf("the path was kept: %s", b)
	}

	var seen atomic.Value
	w.old.Store(ptr(func(_ http.ResponseWriter, r *http.Request) { seen.Store(r.Header.Get("X-Request-Id")) }))
	w.new.Store(ptr(fail))
	res, err := http.Get(w.URL + "/read/1")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	r = kept(trail.Retried)
	if id := res.Header.Get("X-Request-Id"); id != r.ID || seen.Load() != id {
		t.Errorf("the user saw %q, the service %q and Ferry kept %q", id, seen.Load(), r.ID)
	}
	if len(r.Tries) != 2 || !r.Tries[0].New || r.Tries[0].Failure != "status" || r.Tries[1].New || r.Tries[1].Start < r.Tries[0].Took {
		t.Errorf("%+v", r.Tries)
	}
	w.send("POST", "/safe", "x")
	if r = kept(trail.Failed); r.Service != "new" || r.Status != 500 {
		t.Errorf("%+v", r)
	}

	w.new.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, `{"from":"y"}`) }))
	w.old.Store(ptr(func(rw http.ResponseWriter, _ *http.Request) { fmt.Fprint(rw, `{"from":"x"}`) }))
	w.send("GET", "/read/1", "", "traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	if r = kept(trail.Asked); r.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("%+v", r)
	}
	w.update(func(c *routing.Config) { c.Weight, c.ShadowPercent = 0, 100 })
	w.send("GET", "/read/1", "")
	if r = kept(trail.Differs); r.Why != trail.Nobody || r.Compared == nil || len(r.Compared.Differences) != 1 || strings.Contains(r.Compared.Differences[0], "y") {
		t.Errorf("%+v %+v", r, r.Compared)
	}

	w.update(func(c *routing.Config) {
		c.Hold, c.ShadowPercent = &migration.Hold{ID: "h", Limit: migration.Duration(100 * time.Millisecond)}, 0
	})
	w.send("GET", "/read/1", "")
	if r = kept(trail.Waited); r.Waited < 20_000 || r.Took < r.Waited {
		t.Errorf("%+v", r)
	}
}

// Trouble must not fill the memory.
func TestFewRequestsAreKept(t *testing.T) {
	var k keeper
	for i := range 1000 {
		k.keep(trail.Record{Kept: trail.Failed})
		k.keep(trail.Record{Kept: trail.Slowest, Took: int64(i)})
	}
	got := k.take()
	if len(got) != perSecond[trail.Failed]+1 || got[len(got)-1].Took != 999 {
		t.Errorf("%d requests were kept", len(got))
	}
	most := 1
	for _, n := range perSecond {
		most += n
	}
	if most > trail.MaxMessage {
		t.Errorf("%d requests don't fit into a message", most)
	}
}

// Only a switch makes a request wait. A busy computer also delays requests, and
// they must not be blamed on a switch that never ran.
func TestOnlyASwitchMakesRequestsWait(t *testing.T) {
	g := &gate{changed: make(chan struct{}, 1)}
	g.apply(routing.Config{Version: 1})
	_, held, done, err := g.enter(t.Context())
	if err != nil || held != 0 {
		t.Fatalf("held for %s without a switch: %v", held, err)
	}
	done()
	g.apply(routing.Config{Version: 2, Hold: &migration.Hold{ID: "h", Limit: migration.Duration(30 * time.Millisecond)}})
	if _, held, done, err = g.enter(t.Context()); err != nil || held < 20*time.Millisecond {
		t.Fatalf("held for %s: %v", held, err)
	}
	done()
}
