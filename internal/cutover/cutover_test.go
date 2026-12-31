package cutover

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ferry/internal/pgmove"
)

// fake records state and fails at one chosen call.
type fake struct {
	calls     []string
	failAt    int
	lostReply bool // the commit works but its answer is lost
	hang      string
	down      bool

	held, committed bool
	blocked         [2]bool
	badWrites       bool
}

func (f *fake) call(ctx context.Context, name string) error {
	f.calls = append(f.calls, name)
	// Requests run only while not held. They must always find a writable side.
	if !f.held {
		live := pgmove.Source
		if f.committed {
			live = pgmove.Target
		}
		f.badWrites = f.badWrites || f.blocked[live]
	}
	if name == f.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if len(f.calls) == f.failAt {
		return errors.New("injected")
	}
	return ctx.Err()
}

func (f *fake) Fence(ctx context.Context, s pgmove.Side, _ string, _ time.Duration) error {
	err := f.call(ctx, "fence")
	if err == nil {
		f.blocked[s] = true
	}
	return err
}
func (f *fake) KeepFence(ctx context.Context, _ pgmove.Side, _ string, _ time.Duration) error {
	return f.call(ctx, "keep")
}
func (f *fake) Unblock(ctx context.Context, s pgmove.Side) error {
	err := f.call(ctx, "unblock")
	if err == nil {
		f.blocked[s] = false
	}
	return err
}
func (f *fake) Marker(ctx context.Context, _ pgmove.Side, _ string) error {
	return f.call(ctx, "marker")
}
func (f *fake) WaitMarker(ctx context.Context, _ pgmove.Side, _ string) error {
	return f.call(ctx, "wait")
}
func (f *fake) CopySequences(ctx context.Context, _ pgmove.Side) error { return f.call(ctx, "seq") }
func (f *fake) Hold(ctx context.Context, _ string, _ time.Duration) error {
	err := f.call(ctx, "hold")
	f.held = true // even a failed call may have reached the proxies
	return err
}
func (f *fake) Drained(ctx context.Context, _ string) (bool, error) {
	err := f.call(ctx, "drained")
	return err == nil, err
}
func (f *fake) Commit(ctx context.Context, _ string) error {
	err := f.call(ctx, "commit")
	if err == nil {
		f.committed, f.held = true, false
		if f.lostReply {
			return errors.New("connection lost")
		}
	}
	return err
}
func (f *fake) Committed(context.Context, string) (bool, error) {
	if f.down {
		return false, errors.New("down")
	}
	return f.committed, nil
}
func (f *fake) Release(ctx context.Context, _, _ string) error {
	err := f.call(ctx, "release")
	f.held = false
	return err
}
func (f *fake) Record(context.Context, string, string, time.Duration, error) {}

func TestFaultAtEveryStepLeavesOldSideInUse(t *testing.T) {
	clean := &fake{blocked: [2]bool{false, true}}
	if err := Run(context.Background(), clean, clean, "x", pgmove.Source, time.Second); err != nil {
		t.Fatal(err)
	}
	if !clean.committed || clean.blocked != [2]bool{true, false} || clean.badWrites {
		t.Fatalf("%+v", clean)
	}
	for i := 1; i <= len(clean.calls); i++ {
		t.Run(fmt.Sprint(i, "-", clean.calls[i-1]), func(t *testing.T) {
			f := &fake{failAt: i, blocked: [2]bool{false, true}}
			if err := Run(context.Background(), f, f, "x", pgmove.Source, time.Second); err == nil {
				t.Fatal("reported success")
			}
			if f.committed || f.held || f.badWrites || f.blocked != [2]bool{false, true} {
				t.Fatalf("%+v", f)
			}
		})
	}
}

func TestSlowStepEndsBeforeTheLimit(t *testing.T) {
	for _, hang := range []string{"drained", "wait", "seq", "commit"} {
		f := &fake{hang: hang, blocked: [2]bool{false, true}}
		start := time.Now()
		if err := Run(context.Background(), f, f, "x", pgmove.Source, 500*time.Millisecond); err == nil || f.committed {
			t.Fatal("reported success")
		}
		if d := time.Since(start); d > 450*time.Millisecond {
			t.Errorf("%s: gave up after %s, later than the limit allows", hang, d)
		}
	}
}

func TestLostCommitAnswer(t *testing.T) {
	f := &fake{lostReply: true, blocked: [2]bool{false, true}}
	if err := Run(context.Background(), f, f, "x", pgmove.Source, time.Second); err != nil || !f.committed || !f.blocked[pgmove.Source] {
		t.Fatalf("%v %+v", err, f)
	}
	// If nobody can tell, the old side must stay blocked: opening it could
	// accept writes that the new side never sees.
	f = &fake{lostReply: true, down: true, blocked: [2]bool{false, true}}
	if err := Run(context.Background(), f, f, "x", pgmove.Source, time.Second); !errors.Is(err, ErrUnknown) || !f.blocked[pgmove.Source] {
		t.Fatalf("%v %+v", err, f)
	}
	if strings.Contains(strings.Join(f.calls, " "), "release") {
		t.Fatal("released without knowing the result")
	}
}
