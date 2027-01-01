package proxy

import (
	"context"
	"sync"
	"time"

	"ferry/internal/routing"
)

// gate hands the current config to each request and can hold new requests
// while running ones finish. It is what makes the database switch safe.
type gate struct {
	mu       sync.Mutex
	cfg      *routing.Config
	inflight int
	// waiting is closed to release held requests. It is nil when not holding.
	waiting chan struct{}
	holdID  string
	state   string // "", draining, drained or expired
	timer   *time.Timer
	changed chan struct{} // signals that state should be reported now
}

func newGate() *gate { return &gate{changed: make(chan struct{}, 1)} }

func (g *gate) poke() {
	select {
	case g.changed <- struct{}{}:
	default:
	}
}

// enter waits out a hold, then registers a request. Every request that got a
// config must call the returned function when it is completely finished. held is
// zero unless a switch held the request: a busy computer isn't a switch.
func (g *gate) enter(ctx context.Context) (cfg *routing.Config, held time.Duration, done func(), err error) {
	var since time.Time
	for {
		g.mu.Lock()
		if g.waiting == nil {
			g.inflight++
			cfg = g.cfg
			g.mu.Unlock()
			if !since.IsZero() {
				held = time.Since(since)
			}
			return cfg, held, sync.OnceFunc(g.leave), nil
		}
		wait := g.waiting
		g.mu.Unlock()
		if since.IsZero() {
			since = time.Now()
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, 0, nil, ctx.Err()
		}
	}
}

func (g *gate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inflight--
	g.checkDrained()
}

func (g *gate) checkDrained() {
	if g.state == "draining" && g.inflight == 0 {
		g.state = "drained"
		g.poke()
	}
}

func (g *gate) release() {
	if g.waiting != nil {
		close(g.waiting)
		g.waiting = nil
	}
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
}

// apply installs a newer config and starts or ends a hold.
func (g *gate) apply(c routing.Config) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cfg != nil && c.Version <= g.cfg.Version {
		return false
	}
	g.cfg = &c
	switch {
	case c.Hold == nil:
		g.holdID, g.state = "", ""
		g.release()
	case c.Hold.ID != g.holdID:
		g.release()
		id := c.Hold.ID
		g.holdID, g.state, g.waiting = id, "draining", make(chan struct{})
		// The proxy enforces the limit itself, so users never wait on a
		// control plane that has gone away.
		g.timer = time.AfterFunc(c.Hold.Limit.D(), func() { g.expire(id) })
		g.checkDrained()
	}
	g.poke()
	return true
}

func (g *gate) expire(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.holdID == id && g.waiting != nil {
		g.state = "expired"
		g.release()
		g.poke()
	}
}

func (g *gate) current() (cfg *routing.Config, holdID, state string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cfg, g.holdID, g.state
}
