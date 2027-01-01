// Package cutover runs the database switch: a fixed list of steps where any
// failure before the commit puts everything back.
package cutover

import (
	"context"
	"errors"
	"fmt"
	"time"

	"ferry/internal/migration"
	"ferry/internal/pgmove"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
)

var tracer = otel.Tracer("ferry/cutover")

// Data is what the switch needs from the databases.
type Data interface {
	Fence(ctx context.Context, s pgmove.Side, id string, ttl time.Duration) error
	KeepFence(ctx context.Context, s pgmove.Side, id string, minLeft time.Duration) error
	Unblock(ctx context.Context, s pgmove.Side) error
	Marker(ctx context.Context, s pgmove.Side, id string) error
	WaitMarker(ctx context.Context, s pgmove.Side, id string) error
	CopySequences(ctx context.Context, from pgmove.Side) error
}

// Control is what the switch needs from the control plane.
type Control interface {
	// Hold asks every proxy to pause.
	Hold(ctx context.Context, id string, limit time.Duration) error
	// Drained reports whether every proxy has paused. An error ends the attempt.
	Drained(ctx context.Context, id string) (bool, error)
	// Commit moves traffic to the other side, if every proxy is still holding.
	Commit(ctx context.Context, id string) error
	// Committed waits for any commit in progress and reports the result.
	Committed(ctx context.Context, id string) (bool, error)
	// Release ends the pause without moving traffic.
	Release(ctx context.Context, id, reason string) error
	// Record keeps a step for people to read. It must not fail the switch.
	Record(ctx context.Context, id, step string, took time.Duration, err error)
}

// ErrUnknown means the control plane couldn't say whether the switch happened.
// Nothing may be undone until it can.
var ErrUnknown = errors.New("the result of the switch is not known yet")

// Run switches applications from one side to the other. It returns nil only if
// traffic has moved.
func Run(ctx context.Context, d Data, c Control, id string, from pgmove.Side, limit time.Duration) error {
	start := time.Now()
	// Proxies start their own limit later than this, so ours always ends first.
	deadline := start.Add(limit)
	// What is left after the commit is for making the old side writable again.
	margin := limit - migration.CommitWithin(limit)
	sctx, cancel := context.WithDeadline(ctx, deadline.Add(-margin))
	defer cancel()
	to := from.Other()

	steps := []struct {
		name string
		run  func() error
	}{
		{"Hold new requests", func() error { return c.Hold(sctx, id, limit) }},
		{"Wait for running requests", func() error {
			for {
				ok, err := c.Drained(sctx, id)
				if ok || err != nil {
					return err
				}
				select {
				case <-sctx.Done():
					return errors.New("not every proxy confirmed in time")
				case <-time.After(10 * time.Millisecond):
				}
			}
		}},
		{"Block writes to the " + from.String(), func() error { return d.Fence(sctx, from, id, time.Until(deadline)) }},
		{"Let the " + to.String() + " catch up", func() error {
			if err := d.Marker(sctx, from, "switch-"+id); err != nil {
				return err
			}
			return d.WaitMarker(sctx, to, "switch-"+id)
		}},
		{"Carry over ID counters", func() error { return d.CopySequences(sctx, from) }},
		{"Open the " + to.String(), func() error { return d.Unblock(sctx, to) }},
		{"Keep the " + from.String() + " blocked", func() error { return d.KeepFence(sctx, from, id, margin) }},
		{"Move traffic", func() error { return c.Commit(sctx, id) }},
	}
	var records []func()
	defer func() {
		for _, r := range records {
			r()
		}
	}()
	for i, s := range steps {
		t := time.Now()
		_, span := tracer.Start(ctx, s.name)
		err := s.run()
		last := i == len(steps)-1
		if last && err != nil {
			// The commit may have worked even though its answer was lost.
			if done, cerr := c.Committed(ctx, id); cerr != nil {
				return fmt.Errorf("%w: %w", ErrUnknown, cerr)
			} else if done {
				err = nil
			}
		}
		took := time.Since(t)
		if err != nil {
			span.SetStatus(codes.Error, "")
		}
		span.End()
		// Recorded at the end, so that bookkeeping doesn't lengthen the pause.
		records = append(records, func() { c.Record(context.WithoutCancel(ctx), id, s.name, took, err) })
		if err != nil {
			err = fmt.Errorf("%s: %w", s.name, err)
			return errors.Join(err, Undo(ctx, d, c, id, from, err.Error()))
		}
	}
	return nil
}

// Undo returns to the state before a switch that did not commit. It is also
// what a new worker runs when it finds a switch that somebody else left.
func Undo(ctx context.Context, d Data, c Control, id string, from pgmove.Side, reason string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	var err error
	for {
		// Writable first, then release, so that released requests succeed.
		err = d.Unblock(ctx, from)
		if err == nil || errors.Is(err, pgmove.ErrSuperseded) {
			break
		}
		select {
		case <-ctx.Done():
			// Release anyway: reads can still be answered. The worker opens the
			// database once it can be reached again.
			return errors.Join(err, c.Release(context.WithoutCancel(ctx), id, reason))
		case <-time.After(100 * time.Millisecond):
		}
	}
	// Nothing may write to the side that isn't in use.
	ferr := d.Fence(ctx, from.Other(), "undone-"+id, 0)
	return errors.Join(err, ferr, c.Release(ctx, id, reason))
}
