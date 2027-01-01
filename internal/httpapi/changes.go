package httpapi

import (
	"context"
	"sync"
	"time"
)

// changes wakes up requests that wait for a migration to change.
type changes struct {
	mu   sync.Mutex
	next chan struct{}
	live bool
}

// wait returns a channel that closes at the next change of any migration, and
// how long to trust it. Ask before reading the state, or a change in between is
// missed.
func (c *changes) wait() (<-chan struct{}, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.next == nil {
		c.next = make(chan struct{})
	}
	if c.live {
		return c.next, lookStep
	}
	return c.next, pollStep
}

func (c *changes) wake(live bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.live = live
	if c.next != nil {
		close(c.next)
		c.next = nil
	}
}

// Watch listens for changes, so that proxies hear of them at once. Without it,
// or while the database can't be reached, waiting requests look often instead.
func (s *Server) Watch(ctx context.Context) error {
	s.Store.Listen(ctx, s.changes.wake, func() { s.changes.wake(true) })
	return nil
}
