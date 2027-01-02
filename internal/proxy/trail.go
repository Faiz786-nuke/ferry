package proxy

import (
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"ferry/internal/httpx"
	"ferry/internal/routing"
	"ferry/internal/trail"
)

// trip collects what a request goes through.
type trip struct {
	start    time.Time
	waited   time.Duration
	route    string
	why      string
	position int
	tries    [2]*attempt
	mirror   *mirrorJob
}

func (t *trip) add(a *attempt) {
	if t.tries[0] == nil {
		t.tries[0] = a
	} else {
		t.tries[1] = a
	}
}

func (t *trip) record(r *http.Request, cfg *routing.Config, service string, status int, took time.Duration) trail.Record {
	rec := trail.Record{ID: httpx.RequestID(r.Context()), TraceID: httpx.TraceID(r.Context()), At: t.start, Method: r.Method, Route: t.route, Status: status,
		Service: service, Version: cfg.Version, Why: t.why, Weight: cfg.Weight, Position: t.position, Waited: t.waited.Microseconds(), Took: took.Microseconds(), Tries: []trail.Try{}}
	for _, a := range t.tries {
		if a == nil {
			continue
		}
		x := trail.Try{New: a.isNew, Start: a.start.Sub(t.start).Microseconds(), Took: a.lasted.Microseconds(), Status: a.status}
		if a.failed {
			x.Failure = a.reason
		}
		rec.Tries = append(rec.Tries, x)
	}
	return rec
}

// perSecond limits how many requests are kept for each reason, so that a bad
// day can't fill the memory or the control database.
var perSecond = map[string]int{trail.Failed: 10, trail.Retried: 10, trail.Differs: 10, trail.Waited: 5, trail.Asked: 10}

// keeper holds the requests worth a look until they are sent.
type keeper struct {
	worst   atomic.Int64 // microseconds of the slowest request lately
	mu      sync.Mutex
	kept    []trail.Record
	count   map[string]int
	slowest *trail.Record
}

// reason says why a request should be kept, or nothing.
func (k *keeper) reason(service string, status int, waited, took time.Duration, sampled bool) string {
	switch {
	case status >= 500:
		return trail.Failed
	case service == "old_after_retry":
		return trail.Retried
	case waited >= time.Millisecond:
		return trail.Waited
	case sampled:
		return trail.Asked
	case took.Microseconds() > k.worst.Load():
		return trail.Slowest
	}
	return ""
}

func (k *keeper) keep(r trail.Record) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if r.Kept == trail.Slowest {
		if k.slowest == nil || r.Took > k.slowest.Took {
			k.slowest = &r
			k.worst.Store(r.Took)
		}
		return
	}
	if k.count == nil {
		k.count = map[string]int{}
	}
	if k.count[r.Kept] < perSecond[r.Kept] {
		k.count[r.Kept]++
		k.kept = append(k.kept, r)
	}
}

// take returns what was kept since the last call. The agent calls it every second.
func (k *keeper) take() []trail.Record {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := k.kept
	if k.slowest != nil {
		out = append(out, *k.slowest)
	}
	k.kept, k.count, k.slowest = nil, nil, nil
	k.worst.Store(0)
	return out
}
