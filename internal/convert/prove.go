package convert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"ferry/internal/convert/sandbox"
	"ferry/internal/convert/target"
	"ferry/internal/convert/trace"
	"ferry/internal/replay"
)

const (
	// enoughNoticed is the share of deliberate changes, in percent, that the
	// requests of a route have to notice.
	enoughNoticed = 80
	// maxChanges limits how many are tried, spread evenly over the code.
	maxChanges = 1000
	helpers    = 5 // sandboxes that try changes at the same time
)

// Proof is the result of all checks, for one version of the new code.
type Proof struct {
	Time   time.Time    `json:"time"`
	Code   string       `json:"code"` // fingerprint of the new service
	Routes []RouteProof `json:"routes"`
	// Whole lists reasons that hold back every route.
	Whole     []string `json:"whole,omitempty"`
	Old       Speed    `json:"old"`
	New       Speed    `json:"new"`
	Silenced  []string `json:"silenced,omitempty"`  // lint findings that the code turned off
	BuiltSQL  []string `json:"built_sql,omitempty"` // SQL that isn't fixed text
	Unreached []string `json:"unreached,omitempty"` // new code that no request ran
	Skipped   int      `json:"skipped,omitempty"`   // deliberate changes that weren't tried
	Refused   int      `json:"refused,omitempty"`   // deliberate changes that don't compile
	// OldStopped says how the old service ended when its database failed.
	OldStopped string `json:"old_stopped,omitempty"`
}

// RouteProof is the part of one route.
type RouteProof struct {
	Requests, Hidden int
	Tried, Noticed   int
	// Unnoticed says which deliberate changes no request saw.
	Unnoticed []string `json:"unnoticed,omitempty"`
	Reasons   []string `json:"reasons,omitempty"`
	// Code lists lines of the new service that the requests of the route ran.
	Code []Lines `json:"code,omitempty"`
}

// Proven reports whether nothing speaks against the route.
func (p *Proof) Proven(route int) bool {
	return p != nil && len(p.Whole) == 0 && len(p.Routes[route].Reasons) == 0
}

// Speed is the result of a short load test through the same relay.
type Speed struct {
	PerSecond float64       `json:"per_second"`
	P95       time.Duration `json:"p95"`
	Memory    int64         `json:"memory"`
	Failed    int           `json:"failed"`
}

// Prove runs every check on the new service.
func (s *State) Prove(ctx context.Context, w io.Writer) (*Proof, error) {
	p, err := s.project(ctx)
	if err != nil {
		return nil, err
	}
	files, err := s.lang().Read(s.New)
	if err != nil {
		return nil, err
	}
	// Ferry's own output doesn't belong to the code.
	files = slices.DeleteFunc(files, func(f sandbox.File) bool { return slices.Contains(s.written(), f.Path) })
	pr := &Proof{Time: time.Now().UTC(), Code: fingerprint(files), Routes: make([]RouteProof, len(s.Routes)), Silenced: s.lang().Silenced(files)}
	s.fromRecords(pr)

	var mu sync.Mutex
	say := func(format string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(w, format+"\n", a...)
	}
	hold := func(format string, a ...any) {
		say("  "+format, a...)
		mu.Lock()
		defer mu.Unlock()
		pr.Whole = append(pr.Whole, fmt.Sprintf(format, a...))
	}

	say("Comparing all requests...")
	err = s.withBox(ctx, func(box *sandbox.Sandbox) error { return s.compareAll(ctx, box, files, pr) })
	var be *target.BuildError
	if errors.As(err, &be) {
		return nil, be
	}
	if err != nil {
		return nil, err
	}

	say("Looking for races, unsafe code and known vulnerabilities, and making deliberate mistakes...")
	work := []func() error{
		func() error {
			return s.withBox(ctx, func(box *sandbox.Sandbox) error { return s.races(ctx, box, files, hold) })
		},
		func() error {
			return s.withBox(ctx, func(box *sandbox.Sandbox) error {
				if out, err := s.lang().Lint(ctx, box, files); err != nil {
					return err
				} else if out != "" {
					hold("the linter has findings:\n%s", short(out, 3000))
				}
				if out, err := s.lang().Vulnerable(ctx, box, files); err != nil {
					hold("couldn't check for known vulnerabilities: %v", err)
				} else if out != "" {
					hold("known vulnerabilities:\n%s", short(out, 3000))
				}
				built, err := s.lang().BuiltSQL(ctx, box, files)
				if err != nil {
					return err
				}
				pr.BuiltSQL = built
				found, err := Leaks(ctx, box, &Project{Files: files})
				for _, n := range found {
					hold("%s %s", n.Where, n.What)
				}
				return err
			})
		},
		func() error { return s.mistakes(ctx, files, pr, say) },
	}
	errs := make([]error, len(work))
	var wg sync.WaitGroup
	for i, f := range work {
		wg.Go(func() { errs[i] = f() })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	// Alone, because the other checks would slow it down.
	say("Comparing speed, and what happens when the database fails...")
	if err := s.withBox(ctx, func(box *sandbox.Sandbox) error { return s.speedAndFailure(ctx, box, p, files, pr) }); err != nil {
		return nil, err
	}
	s.Proof = pr
	return pr, s.save()
}

func (s *State) withBox(ctx context.Context, f func(*sandbox.Sandbox) error) (err error) {
	box, err := sandbox.Open(ctx, s.lang().Images()...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, box.Close()) }()
	return f(box)
}

// fromRecords adds what is known without running anything.
func (s *State) fromRecords(pr *Proof) {
	for i, r := range s.Routes {
		if r.Skipped != "" {
			pr.Routes[i].Reasons = append(pr.Routes[i].Reasons, "not converted: "+r.Skipped)
		}
	}
	for _, g := range s.openGaps() {
		why := fmt.Sprintf("no request reached %s:%d of the old code", g.File, g.Line)
		if len(g.Routes) == 0 {
			pr.Whole = append(pr.Whole, why)
		}
		for _, i := range g.Routes {
			pr.Routes[i].Reasons = append(pr.Routes[i].Reasons, why)
		}
	}
}

func (s *State) compareAll(ctx context.Context, box *sandbox.Sandbox, files []sandbox.File, pr *Proof) error {
	built, err := s.lang().Build(ctx, box, files)
	if err != nil {
		return err
	}
	if err := box.Template(ctx, s.facts.Schema, trace.Prepare); err != nil {
		return err
	}
	return s.run(ctx, box, built, nil, func(v *sandbox.Service, db *sandbox.Database) error {
		tr, err := trace.Run(ctx, v.URL, db.Admin, s.requests())
		if err != nil {
			return err
		}
		diffs, err := trace.Compare(s.facts.Trace, tr, s.facts.Volatile)
		if err != nil {
			return err
		}
		for i, r := range judge(s.facts.Cases, diffs, len(s.Routes)) {
			p := &pr.Routes[i]
			p.Requests, p.Hidden = r.Requests, r.Hidden
			if s.Routes[i].Skipped != "" {
				continue
			}
			if r.Requests == 0 {
				p.Reasons = append(p.Reasons, "no request tests it")
			} else if !r.ok() {
				p.Reasons = append(p.Reasons, fmt.Sprintf("%d of %d requests give another result", len(r.Failed)+r.HiddenFailed, r.Requests))
			}
		}
		return nil
	})
}

// run starts the new service on a fresh database.
func (s *State) run(ctx context.Context, box *sandbox.Sandbox, b *target.Built, more map[string]string, f func(*sandbox.Service, *sandbox.Database) error) (err error) {
	db, err := box.Database(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Drop(context.WithoutCancel(ctx))) }()
	env := map[string]string{}
	for _, m := range []map[string]string{s.Config.Env, more} {
		for k, v := range m {
			env[k] = v
		}
	}
	v, err := b.Start(ctx, box, env, s.Config.DatabaseEnv, db.AppURL)
	if err != nil {
		return err
	}
	defer v.Stop()
	return f(v, db)
}

// races plays all requests in several clients at once: with the race detector,
// and then without it. The detector needs 5 to 10 times the memory, so only the
// second run says whether the service gets by with the usual limit.
func (s *State) races(ctx context.Context, box *sandbox.Sandbox, files []sandbox.File, hold func(string, ...any)) error {
	if err := box.Template(ctx, s.facts.Schema, trace.Prepare); err != nil {
		return err
	}
	for _, build := range []func(context.Context, *sandbox.Sandbox, []sandbox.File) (*target.Built, error){s.lang().BuildRace, s.lang().Build} {
		built, err := build(ctx, box, files)
		if err != nil {
			return err
		}
		if built == nil {
			continue
		}
		held := false
		if err := s.atOnce(ctx, box, built, files, func(f string, a ...any) { held = true; hold(f, a...) }); err != nil || held {
			return err
		}
	}
	return nil
}

func (s *State) atOnce(ctx context.Context, box *sandbox.Sandbox, built *target.Built, files []sandbox.File, hold func(string, ...any)) error {
	return s.run(ctx, box, built, map[string]string{"GORACE": "halt_on_error=1 exitcode=66"}, func(v *sandbox.Service, _ *sandbox.Database) error {
		errs := make([]error, 6)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				for range 2 {
					if _, errs[i] = trace.Each(ctx, v.URL, nil, s.requests(), func(int, trace.Step) error { return nil }); errs[i] != nil {
						return
					}
				}
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
		ended, err := v.Stopped(ctx)
		if err != nil {
			return err
		}
		if ended != "" {
			logs := v.Logs()
			var at []string
			for _, p := range s.lang().Places(logs) {
				if slices.ContainsFunc(files, func(f sandbox.File) bool { return strings.HasPrefix(p, f.Path+":") }) {
					at = append(at, p)
				}
			}
			what := "it stopped during parallel requests (" + ended + ")"
			if strings.Contains(logs, "DATA RACE") {
				what = "requests that run at the same time use the same data without a lock"
			}
			if len(at) > 0 {
				what += ", at " + strings.Join(at[:min(len(at), 6)], ", ")
			}
			hold("%s", what)
			return nil
		}
		if !v.Signal(ctx, 25*time.Second) {
			hold("it doesn't stop by itself after SIGTERM, so a deployment could cut off requests")
		}
		return nil
	})
}

// mistakes finds out whether the requests would notice wrong code.
func (s *State) mistakes(ctx context.Context, files []sandbox.File, pr *Proof, say func(string, ...any)) error {
	var changes, refused []target.Change
	reachedBy := map[int][]int{} // change to requests
	var todo []target.Change
	noticed := map[int]bool{}
	var ignore map[int]bool // requests that say nothing about a change
	var mu sync.Mutex
	jobs := make(chan target.Change)
	ready := make(chan struct{})

	one := func(first bool) error {
		return s.withBox(ctx, func(box *sandbox.Sandbox) error {
			if !first {
				select { // the first one fills the build cache and makes the list
				case <-ready:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			built, err := s.lang().BuildChanged(ctx, box, files)
			if err != nil {
				return err
			}
			if err := box.Template(ctx, s.facts.Schema, trace.Prepare); err != nil {
				return err
			}
			if first {
				changes, refused = built.Changes, built.Refused
				if ignore, err = s.reached(ctx, box, built.Built, reachedBy); err != nil {
					return err
				}
				for _, c := range changes {
					if s.matters(reachedBy[c.ID]) {
						todo = append(todo, c)
					}
				}
				if n := len(todo); n > maxChanges {
					var some []target.Change
					for i := range maxChanges {
						some = append(some, todo[i*n/maxChanges])
					}
					todo, pr.Skipped = some, n-maxChanges
				}
				say("  trying %d deliberate mistakes", len(todo))
				close(ready)
			}
			for c := range jobs {
				seen, err := s.notices(ctx, box, built.Built, c.ID, reachedBy[c.ID][0], ignore)
				if err != nil {
					return fmt.Errorf("deliberate change in %s:%d: %w", c.File, c.Line, err)
				}
				mu.Lock()
				noticed[c.ID] = seen
				mu.Unlock()
			}
			return nil
		})
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make([]error, helpers)
	var wg sync.WaitGroup
	for i := range helpers {
		wg.Go(func() {
			if errs[i] = one(i == 0); errs[i] != nil {
				cancel()
			}
		})
	}
	go func() {
		defer close(jobs)
		select {
		case <-ready:
		case <-ctx.Done():
			return
		}
		for _, c := range todo {
			select {
			case jobs <- c:
			case <-ctx.Done():
				return
			}
		}
	}()
	wg.Wait()
	for _, err := range errs {
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	s.countRefused(pr, changes, refused, reachedBy)
	s.countNoticed(pr, changes, todo, reachedBy, noticed)
	return nil
}

func (s *State) countNoticed(pr *Proof, changes, todo []target.Change, reachedBy map[int][]int, noticed map[int]bool) {
	for _, c := range todo {
		routes := map[int]bool{}
		for _, i := range reachedBy[c.ID] {
			if r := s.facts.Cases[i].Route; s.Routes[r].Skipped == "" {
				routes[r] = true
			}
		}
		for r := range routes {
			p := &pr.Routes[r]
			if p.Tried++; noticed[c.ID] {
				p.Noticed++
			} else {
				p.Unnoticed = append(p.Unnoticed, fmt.Sprintf("%s:%d  %s", c.File, c.Line, c.What))
			}
		}
	}
	for i := range pr.Routes {
		p := &pr.Routes[i]
		if s.Routes[i].Skipped == "" && p.Requests > 0 && (p.Tried == 0 || p.Noticed*100 < p.Tried*enoughNoticed) {
			p.Reasons = append(p.Reasons, fmt.Sprintf("its requests noticed only %d of %d deliberate mistakes; add more requests", p.Noticed, p.Tried))
		}
	}
	for _, c := range changes {
		for _, i := range reachedBy[c.ID] {
			pr.ran(s.facts.Cases[i].Route, c.File, c.Line)
		}
		if at := fmt.Sprintf("%s:%d", c.File, c.Line); len(reachedBy[c.ID]) == 0 && !slices.Contains(pr.Unreached, at) {
			pr.Unreached = append(pr.Unreached, at)
		}
	}
}

// countRefused holds back routes where the compiler refused most of the changes,
// because the few that are left would say little. No request can reach a refused
// change, so it counts for the routes of the closest one that was accepted.
func (s *State) countRefused(pr *Proof, changes, refused []target.Change, reachedBy map[int][]int) {
	pr.Refused = len(refused)
	near := func(to target.Change) (best target.Change) {
		for _, c := range changes {
			if c.File == to.File && len(reachedBy[c.ID]) > 0 && (best.ID == 0 || abs(c.Line-to.Line) < abs(best.Line-to.Line)) {
				best = c
			}
		}
		return best
	}
	routes := func(c target.Change) map[int]bool {
		out := map[int]bool{}
		for _, i := range reachedBy[c.ID] {
			out[s.facts.Cases[i].Route] = true
		}
		return out
	}
	kept, lost := map[int]int{}, map[int]int{}
	for _, c := range changes {
		for r := range routes(c) {
			kept[r]++
		}
	}
	for _, c := range refused {
		for r := range routes(near(c)) {
			lost[r]++
		}
	}
	for r, n := range lost {
		if n > kept[r] && s.Routes[r].Skipped == "" {
			pr.Routes[r].Reasons = append(pr.Routes[r].Reasons, fmt.Sprintf("the compiler refused %d of its %d deliberate mistakes, so the others say little", n, n+kept[r]))
		}
	}
}

func abs(n int) int { return max(n, -n) }

// matters reports whether one of the requests belongs to a converted route.
func (s *State) matters(requests []int) bool {
	return slices.ContainsFunc(requests, func(i int) bool { return s.Routes[s.facts.Cases[i].Route].Skipped == "" })
}

// reached notes which requests run into which deliberate change. It returns the
// requests that get another answer without any change, such as those of skipped
// routes. If they counted, every change would seem to be noticed.
func (s *State) reached(ctx context.Context, box *sandbox.Sandbox, b *target.Built, by map[int][]int) (ignore map[int]bool, err error) {
	ignore = map[int]bool{}
	return ignore, s.run(ctx, box, b, map[string]string{"FERRY_CHANGE": "0"}, func(v *sandbox.Service, db *sandbox.Database) error {
		ask := func() (l []int, err error) {
			r, err := http.NewRequestWithContext(ctx, http.MethodGet, v.URL+"/__ferry/reached", nil)
			if err != nil {
				return nil, err
			}
			res, err := http.DefaultClient.Do(r)
			if err != nil {
				return nil, err
			}
			defer res.Body.Close()
			return l, json.NewDecoder(res.Body).Decode(&l)
		}
		start, err := ask() // code that runs once counts for the first request
		if err != nil {
			return err
		}
		tr, err := trace.Each(ctx, v.URL, db.Admin, s.requests(), func(i int, _ trace.Step) error {
			l, err := ask()
			if i == 0 {
				l = append(l, start...)
			}
			for _, id := range l {
				if !slices.Contains(by[id], i) {
					by[id] = append(by[id], i)
				}
			}
			return err
		})
		if err != nil {
			return err
		}
		// With every change off, nothing may differ from the unchanged code.
		diffs, err := trace.Compare(s.facts.Trace, tr, s.facts.Volatile)
		if err != nil {
			return err
		}
		for i, r := range judge(s.facts.Cases, diffs, len(s.Routes)) {
			if s.Routes[i].Matches && !r.ok() {
				return fmt.Errorf("%s behaves differently with the changes built in but switched off", s.Routes[i].name())
			}
		}
		for i, d := range diffs {
			if len(d) > 0 {
				ignore[i] = true
			}
		}
		return nil
	})
}

var errNoAnswer = errors.New("no answer")

// notices turns one change on and looks for a difference. Most changes show at
// the first request that reaches them, so the full run is only a second try.
func (s *State) notices(ctx context.Context, box *sandbox.Sandbox, b *target.Built, id, from int, ignore map[int]bool) (seen bool, err error) {
	reqs := s.requests()
	for _, n := range []int{from + 1, len(reqs)} {
		err = s.run(ctx, box, b, map[string]string{"FERRY_CHANGE": fmt.Sprint(id)}, func(v *sandbox.Service, db *sandbox.Database) error {
			tr, err := trace.Each(ctx, v.URL, db.Admin, reqs[:n], func(i int, got trace.Step) error {
				if got.Failed && !s.facts.Trace.Steps[i].Failed && !ignore[i] {
					return errNoAnswer // don't wait for every other request to time out
				}
				return nil
			})
			if errors.Is(err, errNoAnswer) {
				seen = true
				return nil
			}
			if err != nil {
				return err
			}
			seen, err = s.differs(tr, ignore)
			return err
		})
		var se *sandbox.StartError
		if errors.As(err, &se) {
			return true, ctx.Err() // it doesn't even start
		}
		if err != nil || seen {
			return seen, err
		}
	}
	return false, nil
}

func (s *State) differs(tr trace.Trace, ignore map[int]bool) (bool, error) {
	n := len(tr.Steps)
	old := trace.Trace{Started: s.facts.Trace.Started, Steps: s.facts.Trace.Steps[:n]}
	diffs, err := trace.Compare(old, tr, s.facts.Volatile[:n])
	for i, d := range diffs {
		if len(d) > 0 && !ignore[i] {
			return true, err
		}
	}
	return false, err
}

// speedAndFailure runs the old and the new service in turn, under the same
// conditions.
func (s *State) speedAndFailure(ctx context.Context, box *sandbox.Sandbox, p *Project, files []sandbox.File, pr *Proof) error {
	built, err := s.lang().Build(ctx, box, files)
	if err != nil {
		return err
	}
	o, err := Install(ctx, box, p)
	if err != nil {
		return err
	}
	reqs := s.requests()
	pick := s.oneEach()
	var broken, back [2][]trace.Step
	var stopped [2]string
	measure := func(n int, speed *Speed) func(*sandbox.Service, *sandbox.Database) error {
		return func(v *sandbox.Service, db *sandbox.Database) error {
			tr, err := trace.Run(ctx, v.URL, db.Admin, reqs)
			if err != nil {
				return err
			}
			var reads []replay.Request
			for i, q := range reqs {
				if q.Method == http.MethodGet && s.facts.Trace.Steps[i].Status < 300 && len(s.facts.Trace.Steps[i].Rows) == 0 {
					reads = append(reads, trace.Filled(q, tr.Steps[:i]))
				}
			}
			if len(reads) > 0 {
				press(ctx, v.URL, reads, time.Second) // warm up
				*speed = press(ctx, v.URL, reads, 5*time.Second)
			}
			if speed.Memory, err = v.PeakMemory(ctx); err != nil {
				return err
			}
			if err := db.Break(ctx); err != nil {
				return err
			}
			time.Sleep(300 * time.Millisecond) // let the service notice
			broken[n], err = trace.Again(ctx, v.URL, reqs, tr.Steps, pick)
			if err := errors.Join(err, db.Repair(ctx)); err != nil {
				return err
			}
			time.Sleep(300 * time.Millisecond)
			if back[n], err = trace.Again(ctx, v.URL, reqs, tr.Steps, pick); err != nil {
				return err
			}
			stopped[n], err = v.Stopped(ctx)
			return err
		}
	}
	if err := o.With(ctx, false, measure(0, &pr.Old)); err != nil {
		return err
	}
	if err := s.run(ctx, box, built, nil, measure(1, &pr.New)); err != nil {
		return err
	}
	if stopped[1] != "" {
		pr.Whole = append(pr.Whole, "it stops when the database fails ("+stopped[1]+")")
	}
	pr.OldStopped = stopped[0]
	for n, i := range pick {
		r := s.facts.Cases[i].Route
		if s.Routes[r].Skipped == "" {
			pr.Routes[r].Reasons = append(pr.Routes[r].Reasons, failure(stopped[0] != "", [2]trace.Step{broken[0][n], broken[1][n]}, [2]trace.Step{back[0][n], back[1][n]}, s.facts.Volatile[i])...)
		}
	}
	return nil
}

// failure compares the old and the new service while the database is down, and
// after it came back. An old service that crashes is no model: the new one then
// only has to keep answering, and to recover.
func failure(oldStopped bool, down, back [2]trace.Step, v trace.Volatile) (why []string) {
	if oldStopped {
		if down[1].Failed {
			why = append(why, "it doesn't answer while the database is down")
		}
		if back[1].Failed || back[1].Status >= 500 {
			why = append(why, fmt.Sprintf("after the database comes back it answers %d", back[1].Status))
		}
		return why
	}
	if d := trace.Same(down[0], down[1], v); len(d) > 0 {
		what := fmt.Sprintf("%d in place of %d", down[1].Status, down[0].Status)
		if down[0].Status == down[1].Status {
			what = "both answer " + strconv.Itoa(down[0].Status) + ", but " + strings.Join(d[0].Path, ".") + " differs" // not the values, which can be private
		}
		why = append(why, "it answers differently while the database is down ("+what+")")
	}
	if back[0].Status != back[1].Status {
		why = append(why, fmt.Sprintf("after the database comes back it answers %d and the old service %d", back[1].Status, back[0].Status))
	}
	return why
}

// oneEach picks one request for each route, if possible a successful one.
func (s *State) oneEach() (out []int) {
	for r := range s.Routes {
		best := -1
		for i, c := range s.facts.Cases {
			if c.Route == r && (best < 0 || s.facts.Trace.Steps[best].Status >= 300 && s.facts.Trace.Steps[i].Status < 300) {
				best = i
			}
		}
		if best >= 0 {
			out = append(out, best)
		}
	}
	return out
}

// press sends reading requests from several clients.
func press(ctx context.Context, base string, reqs []replay.Request, d time.Duration) (sp Speed) {
	const clients = 16
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: clients}}
	defer client.CloseIdleConnections()
	var mu sync.Mutex
	var took []time.Duration
	var wg sync.WaitGroup
	start := time.Now()
	for c := range clients {
		wg.Go(func() {
			var mine []time.Duration
			failed := 0
			for i := c; time.Since(start) < d && ctx.Err() == nil; i++ {
				q := reqs[i%len(reqs)]
				t := time.Now()
				r, err := http.NewRequestWithContext(ctx, q.Method, base+q.Path, bytes.NewReader(q.Body))
				if err != nil {
					failed++
					continue
				}
				for k, v := range q.Header {
					r.Header.Set(k, v)
				}
				res, err := client.Do(r)
				if err != nil {
					failed++
					continue
				}
				if _, err := io.Copy(io.Discard, res.Body); err != nil || res.StatusCode >= 500 {
					failed++
				}
				_ = res.Body.Close()
				mine = append(mine, time.Since(t))
			}
			mu.Lock()
			defer mu.Unlock()
			took, sp.Failed = append(took, mine...), sp.Failed+failed
		})
	}
	wg.Wait()
	if len(took) > 0 {
		slices.Sort(took)
		sp.P95, sp.PerSecond = took[len(took)*95/100], float64(len(took))/time.Since(start).Seconds()
	}
	return sp
}
