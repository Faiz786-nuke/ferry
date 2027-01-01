// Command uiserver runs the real dashboard on test data, with a test identity
// provider that signs everyone in as an admin. It is only for browser tests.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"time"

	"ferry/internal/codeview"
	"ferry/internal/httpapi"
	"ferry/internal/httpx"
	"ferry/internal/migration"
	"ferry/internal/oidctest"
	"ferry/internal/perf"
	"ferry/internal/store"
	"ferry/internal/trail"

	"github.com/jackc/pgx/v5"
)

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func main() {
	ctx := context.Background()
	const server = "postgres://postgres:test-only@127.0.0.1:55432/%s?sslmode=disable"
	c, err := pgx.Connect(ctx, fmt.Sprintf(server, "postgres"))
	must(err)
	_, err = c.Exec(ctx, "DROP DATABASE IF EXISTS ferry_ui WITH (FORCE)")
	must(err)
	_, err = c.Exec(ctx, "CREATE DATABASE ferry_ui")
	must(err)
	st, err := store.Open(ctx, fmt.Sprintf(server, "ferry_ui"))
	must(err)
	must(st.Migrate(ctx))
	p, err := st.CreateProject(ctx, "webshop", "admin@example.com", "setup")
	must(err)
	_, err = st.CreateProject(ctx, "empty-project", "admin@example.com", "setup")
	must(err)

	spec := migration.Spec{Legacy: migration.Upstream{URL: "http://orders-old:3000"}, Candidate: migration.Upstream{URL: "http://orders-new:8080"},
		Routes: []migration.Route{{Method: "GET", Path: "/orders/{id}", ReadOnly: true}},
		Data:   &migration.DataMove{SourceRef: "env:FERRY_DSN_OLD", TargetRef: "env:FERRY_DSN_NEW", CandidateURL: "http://orders-new-db:8080", DiskConfirmed: true}}.WithDefaults()
	add := func(name string, path ...migration.Phase) migration.Migration {
		m, err := st.CreateMigration(ctx, p.ID, name, spec, "sam@example.com")
		must(err)
		for _, ph := range path {
			m, err = st.Mutate(ctx, store.Change{ID: m.ID, Actor: "ferry-worker", Action: "auto." + string(ph), Apply: func(m *migration.Migration) error {
				m.Phase, m.OnNewData = ph, ph == migration.Observing
				if ph == migration.CanaryPhase {
					m.Step = 2
				}
				if ph == migration.Ready {
					m.RequestedBy = "sam@example.com"
				}
				m.Reason = "healthy"
				return nil
			}})
			must(err)
		}
		return m
	}
	report := func(m migration.Migration, id string, mismatched int64, breaker bool) {
		h := make([]int64, len(store.Buckets)+1)
		h[3], h[5] = 135, 5
		must(st.SaveReport(ctx, m.ID, store.Report{ProxyID: id, Seq: time.Now().UnixNano(), ConfigVersion: m.Version, BreakerOpen: breaker, Compared: 9400, Mismatched: mismatched,
			Legacy: store.SideCounts{Requests: 140, Hist: h}, Candidate: store.SideCounts{Requests: 46, Hist: h}}))
	}
	// compared adds answers, some of which differ.
	compared := func(m migration.Migration, id string, in ...store.Comparison) {
		none := store.SideCounts{Hist: make([]int64, len(store.Buckets)+1)}
		must(st.SaveReport(ctx, m.ID, store.Report{ProxyID: id, Seq: time.Now().UnixNano(), ConfigVersion: m.Version, Legacy: none, Candidate: none, Answers: in}))
	}
	// Five minutes of traffic for the chart, then a report every second.
	ui, err := pgx.Connect(ctx, fmt.Sprintf(server, "ferry_ui"))
	must(err)
	var live []func(int64)
	running := func(m migration.Migration, id string, weight int64) {
		counts := func(i int64) (store.SideCounts, store.SideCounts) {
			n := 140 + int64(40*math.Sin(float64(i)/23)) + i*7%19
			moved := n * weight / 100
			side := func(n int64, slow int) store.SideCounts {
				h := make([]int64, len(store.Buckets)+1)
				h[2+slow], h[4+slow] = n*9/10, n-n*9/10
				return store.SideCounts{Requests: n, Errors: n / 150 * (i % 41 / 40), Hist: h}
			}
			return side(n-moved, 1+int(i/31%2)), side(moved, int(i/47%2))
		}
		for i := int64(0); i < 300; i++ {
			l, c := counts(i)
			_, err := ui.Exec(ctx, `INSERT INTO samples (migration_id, proxy_id, seq, config_version, at, legacy_reqs, legacy_errs, legacy_hist,
				candidate_reqs, candidate_errs, candidate_hist, compared, mismatched) VALUES ($1,$2,$3,0,now()-$4*interval '1 second',$5,$6,$7,$8,$9,$10,0,0)`,
				m.ID, id, i, 300-i, l.Requests, l.Errors, l.Hist, c.Requests, c.Errors, c.Hist)
			must(err)
		}
		live = append(live, func(i int64) {
			l, c := counts(300 + i)
			must(st.SaveReport(ctx, m.ID, store.Report{ProxyID: id, Seq: time.Now().UnixNano(), ConfigVersion: m.Version, Compared: l.Requests, Legacy: l, Candidate: c}))
		})
	}
	// history plays the rules on made-up traffic, one check every 5 seconds. From
	// check bad on, a share of requests to the new service fails.
	history := func(id string, spec migration.Spec, bad int, share float64) {
		m := migration.Migration{ID: id, Spec: spec, Phase: migration.ShadowPhase}
		var at []time.Time
		start := time.Now().Truncate(time.Microsecond)
		for i := range 200 {
			at = append(at, start.Add(time.Duration(i-200)*5*time.Second))
		}
		m.PhaseSince = at[0]
		var o migration.Observation
		for i, now := range at {
			w := int64(m.Weight())
			results := func(n int64, share float64) migration.Count {
				c := migration.Count{Requests: n, Errors: int64(float64(n) * share)}
				if n > 100 && i%7 == 0 {
					c.Errors++
				}
				return c
			}
			slot := migration.Slot{Old: results(1000*(100-w)/100, 0)}
			if w > 0 {
				slot.New = results(10*w, 0)
				if i >= bad {
					slot.New = results(10*w, share)
				}
			}
			o.Recent = append(o.Recent, slot)
			o.Proxies, o.Compared = 2, o.Compared+1000
			o.Legacy = migration.Side{Requests: slot.Old.Requests, Errors: slot.Old.Errors, P95: 25 * time.Millisecond}
			o.Candidate = migration.Side{Requests: slot.New.Requests, Errors: slot.New.Errors, P95: 10 * time.Millisecond}
			o.StepLegacy, o.StepRequests = o.StepLegacy.Plus(slot.Old), o.StepRequests+slot.New.Requests
			d := migration.Decide(m, o, now)
			must(st.SaveMoment(ctx, id, migration.Moment{At: now, State: m.State(), Observation: o, Decision: d}))
			if d.To != "" {
				if m.Advance(d, o); m.Phase.Terminal() {
					return
				}
				m.PhaseSince, o = now, migration.Observation{}
			}
		}
	}
	// measured makes up response times for stages that each lasted some minutes.
	type part struct {
		stage   perf.Stage
		minutes int
		moved   float64 // share on the new service
	}
	random := rand.New(rand.NewPCG(1, 2))
	seq := int64(0)
	measured := func(m migration.Migration, parts ...part) {
		left := 0
		for _, x := range parts {
			left += x.minutes
		}
		m.PhaseSince = time.Now().Add(-time.Hour) // slots of a minute
		for _, x := range parts {
			for range x.minutes {
				seq++
				msg := perf.Message{ProxyID: "measure", Seq: seq, Seconds: 60, Ago: float64(60 * left)}
				left--
				for i, route := range spec.Routes {
					if route.StayOnOld {
						continue
					}
					for _, isNew := range []bool{false, true} {
						share := 1 - x.moved
						typical := []float64{8, 11, 26}[i%3]
						if isNew {
							share, typical = x.moved, []float64{2.9, 4.2, 27}[i%3]
						}
						row := perf.Row{Stage: x.stage, Route: route.Method + " " + route.Path, New: isNew}
						for n := range int(share * float64(900/(i+1))) {
							ms := typical * math.Exp(.38*random.NormFloat64())
							if n%60 == 0 {
								ms *= 3
							}
							row.Add(n%700 != 699, time.Duration(ms*float64(time.Millisecond)))
						}
						if row.Requests > 0 {
							msg.Rows = append(msg.Rows, row)
						}
					}
				}
				must(st.SavePerformance(ctx, m, msg))
			}
		}
		none := store.SideCounts{Hist: make([]int64, len(store.Buckets)+1)}
		must(st.SaveReport(ctx, m.ID, store.Report{ProxyID: "measure", Seq: time.Now().UnixNano(), Legacy: none, Candidate: none, Leaving: true}))
	}
	// lasted moves the history into the past, as if each step had taken so long.
	lasted := func(m migration.Migration, minutes ...float64) {
		_, err := ui.Exec(ctx, "ALTER TABLE audit_events DISABLE TRIGGER audit_append_only")
		must(err)
		ago := 0.0
		for i := range minutes {
			ago += minutes[len(minutes)-1-i]
			_, err = ui.Exec(ctx, `UPDATE audit_events SET at=now()-$2*interval '1 minute' WHERE id=(SELECT id FROM audit_events WHERE migration_id=$1 ORDER BY id DESC OFFSET $3 LIMIT 1)`, m.ID, ago, i)
			must(err)
		}
		_, err = ui.Exec(ctx, `UPDATE migrations SET created_at=now()-$2*interval '1 minute', phase_since=now()-$3*interval '1 minute' WHERE id=$1`, m.ID, ago, minutes[len(minutes)-1])
		must(err)
		_, err = ui.Exec(ctx, "ALTER TABLE audit_events ENABLE TRIGGER audit_append_only")
		must(err)
	}
	must(st.SetMember(ctx, p.ID, "sam@example.com", "operator", "admin@example.com"))
	must(st.SetMember(ctx, p.ID, "robin@example.com", "approver", "admin@example.com"))
	_, _, err = st.CreateToken(ctx, p.ID, "proxy-eu", "proxy", 90*24*time.Hour, "admin@example.com", "admin@example.com")
	must(err)
	_, old, err := st.CreateToken(ctx, p.ID, "laptop", "viewer", time.Hour, "sam@example.com", "sam@example.com")
	must(err)
	must(st.RevokeToken(ctx, p.ID, old.ID, "admin@example.com"))
	add("draft-move")
	asked := add("asked-move", migration.ShadowPhase, migration.CanaryPhase, migration.Replicating, migration.Verifying, migration.Ready)
	_, err = st.Mutate(ctx, store.Change{ID: asked.ID, Actor: "admin@example.com", Action: "user.request_cutover", Apply: func(m *migration.Migration) error {
		m.RequestedBy = "admin@example.com" // the person the tests sign in as
		return nil
	}})
	must(err)
	full := spec // this one moves only some of the routes
	spec.Data, spec.UnlistedStayOnOld, spec.Canary.StepMinTime = nil, true, migration.Duration(30*time.Minute)
	spec.Routes = append(spec.Routes[:1:1], migration.Route{Method: "POST", Path: "/orders/{id}/attachments/{attachment}", StayOnOld: true})
	spec.Routes = append(spec.Routes, migration.Route{Method: "GET", Path: "/orders", ReadOnly: true}, migration.Route{Method: "POST", Path: "/orders"})
	canary := add("orders-to-go", migration.ShadowPhase, migration.CanaryPhase)
	report(canary, "measure", 0, false)
	measured(canary, part{perf.Before, 26, 0}, part{perf.During, 5, .01}, part{perf.During, 5, .05}, part{perf.During, 9, .25})
	lasted(canary, 31, 45, 19)
	spec = full
	report(canary, "proxy-a", 0, false)
	report(canary, "proxy-b", 0, false)
	compared(canary, "proxy-a", store.Comparison{Route: "GET /orders/{id}", Compared: 21400}, store.Comparison{Route: "GET /orders", Compared: 7316})
	running(canary, "proxy-a", 25)
	running(canary, "proxy-b", 25)
	steps := spec
	steps.Data = nil
	steps.Canary.StepMinTime, steps.Shadow.MinDuration = migration.Duration(3*time.Minute), migration.Duration(time.Minute)
	history(canary.ID, steps, 1000, 0)
	back := add("went-back", migration.ShadowPhase, migration.CanaryPhase, migration.RolledBack)
	history(back.ID, steps, 118, 0.012)
	spec.Routes = append(spec.Routes[:1:1], migration.Route{Method: "GET", Path: "/orders", ReadOnly: true, IgnoreFields: []string{"generated_at"}}, migration.Route{Method: "POST", Path: "/orders"})
	blocked := add("blocked-move", migration.ShadowPhase)
	spec = full
	report(blocked, "proxy-c", 57, false)
	compared(blocked, "proxy-c", store.Comparison{Route: "GET /orders", Compared: 3100}, store.Comparison{Route: "GET /orders/{id}", Compared: 6300, Mismatched: 57,
		Kinds: map[string]int64{"items.*.price differs": 41, "created_at differs": 12, "status 200 became 500": 4}})
	running(blocked, "proxy-c", 0)
	must(st.SaveDataStatus(ctx, blocked.ID, store.DataStatus{Problems: []string{"Table public.events needs a primary key.", "The new database needs wal_level = logical."}}))
	all := []migration.Phase{migration.ShadowPhase, migration.CanaryPhase, migration.Replicating, migration.Verifying, migration.Ready}
	now := time.Now()
	ready := add("ready-move", all...)
	report(ready, "proxy-d", 0, false)
	running(ready, "proxy-d", 100)
	must(st.SaveDataStatus(ctx, ready.ID, store.DataStatus{PreflightOK: true, CopyDone: true, LagBytes: 2048, VerifiedAt: &now, RowsChecked: 184220}))
	spec.Routes = append(spec.Routes[:1:1], migration.Route{Method: "GET", Path: "/orders", ReadOnly: true}, migration.Route{Method: "POST", Path: "/orders"})
	done := add("moved", append(all, migration.Cutover, migration.Observing)...)
	report(done, "proxy-e", 0, false)
	report(done, "measure", 0, false)
	measured(done, part{perf.Before, 40, 0}, part{perf.During, 8, .05}, part{perf.During, 12, .5}, part{perf.During, 25, 1}, part{perf.After, 45, 1})
	lasted(done, 70, 46, 20, 4, 6, 14, .2, 45)
	running(done, "proxy-e", 100)
	must(st.SaveDataStatus(ctx, done.ID, store.DataStatus{PreflightOK: true, CopyDone: true, VerifiedAt: &now, RowsChecked: 184220}))
	for i, s := range []string{"Hold new requests", "Wait for running requests", "Block writes to the old database", "Move traffic"} {
		must(st.SaveCutoverStep(ctx, done.ID, store.CutoverStep{HoldID: "x", Step: s, OK: true, TookMS: int64(20 + 9*i)}))
	}

	b, err := os.ReadFile("../../examples/orders-converted/code.json")
	must(err)
	var code codeview.Comparison
	must(json.Unmarshal(b, &code))
	must(st.SaveCode(ctx, p.ID, canary.ID, code, "sam@example.com"))

	request := func(n int, ago time.Duration, r trail.Record) trail.Record {
		r.ID, r.At, r.Version = fmt.Sprintf("01kdv%021d", n), time.Now().Add(-ago), canary.Version
		if r.Why == "" {
			r.Why, r.Weight, r.Position = trail.Share, 25, 11
			if r.Service == "old" {
				r.Position = 62
			}
		}
		return r
	}
	kept := trail.Message{ProxyID: "proxy-a", Sent: time.Now(), Requests: []trail.Record{
		request(1, 40*time.Second, trail.Record{Method: "GET", Route: "/orders/{id}", Status: 200, Service: "old_after_retry", Kept: trail.Retried, Took: 41_200,
			TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", Tries: []trail.Try{{New: true, Start: 90, Took: 30_100, Status: 503, Failure: "status"}, {Start: 30_260, Took: 10_800, Status: 200}}}),
		request(2, 75*time.Second, trail.Record{Method: "GET", Route: "/orders", Status: 200, Service: "old", Kept: trail.Differs, Took: 12_400,
			Tries:    []trail.Try{{Start: 80, Took: 12_200, Status: 200}},
			Compared: &trail.Comparison{Start: 12_600, Took: 5_300, Tries: 1, Differences: []string{"items.*.total differs"}}}),
		request(3, 110*time.Second, trail.Record{Method: "POST", Route: "/orders", Status: 500, Service: "new", Kept: trail.Failed, Took: 9_100,
			Tries: []trail.Try{{New: true, Start: 70, Took: 8_900, Status: 500, Failure: "status"}}}),
		request(4, 4*time.Minute, trail.Record{Method: "GET", Route: "/orders/{id}", Status: 200, Service: "new", Kept: trail.Waited, Waited: 212_000, Took: 216_300,
			Tries: []trail.Try{{New: true, Start: 212_100, Took: 4_000, Status: 200}}}),
		request(5, 5*time.Minute, trail.Record{Method: "GET", Route: "/orders/{id}", Status: 200, Service: "new", Kept: trail.Asked, Took: 3_350,
			TraceID: "0af7651916cd43dd8448eb211c80319c", Tries: []trail.Try{{New: true, Start: 60, Took: 3_200, Status: 200}}}),
	}}
	for i := range 20 {
		took := int64(24_000 + 1_700*(i*7%11))
		kept.Requests = append(kept.Requests, request(10+i, time.Duration(50+i*13)*time.Second, trail.Record{Method: "GET", Route: "/orders", Status: 200, Service: "old", Kept: trail.Slowest, Took: took,
			Tries: []trail.Try{{Start: 80, Took: took - 200, Status: 200}}}))
	}
	must(st.SaveTrails(ctx, canary.ID, kept))

	go func() {
		for i := int64(0); ; i++ {
			for _, f := range live {
				f(i)
			}
			time.Sleep(time.Second)
		}
	}()

	ln, err := net.Listen("tcp", "127.0.0.1:4173")
	must(err)
	idp := oidctest.New()
	base := "http://127.0.0.1:4173"
	oidc, err := httpapi.NewOIDC(ctx, idp.URL, "ferry", "x", base)
	must(err)
	s := httpapi.New(httpapi.Config{Store: st, Log: httpx.Logger("uiserver"), OIDC: oidc, BaseURL: base, UpstreamAllow: []string{"orders-*:*"}, IPRate: 1000, CallerRate: 1000})
	fmt.Println("ready", base)
	must((&http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}).Serve(ln))
}
