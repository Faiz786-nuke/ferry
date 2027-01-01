package proxy

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"ferry/internal/migration"
	"ferry/internal/routing"
)

// stream sends one line and then stays open until the user leaves.
func stream(header, value string) *http.HandlerFunc {
	return ptr(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set(header, value)
		fmt.Fprint(rw, "data: 1\n")
		rw.(http.Flusher).Flush()
		<-r.Context().Done()
	})
}

// listen returns the first line of a stream, which stays open until the end of the test.
func (w *world) listen(path string) string {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	w.t.Cleanup(cancel)
	r, _ := http.NewRequestWithContext(ctx, "GET", w.URL+path, nil)
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return err.Error()
	}
	w.t.Cleanup(func() { cancel(); res.Body.Close() })
	line, _ := bufio.NewReader(res.Body).ReadString('\n')
	return line
}

// A stream has no end to wait for, so each part must reach the user at once.
func TestStreamsAreNotHeldBack(t *testing.T) {
	for _, h := range [][2]string{{"Content-Type", "text/event-stream; charset=utf-8"}, {"Content-Type", "application/x-ndjson"}, {"X-Accel-Buffering", "no"}} {
		for name, weight := range map[string]int{"old": 0, "new": 100} {
			t.Run(h[1]+" "+name, func(t *testing.T) {
				w := setup(t, weight, 100)
				w.old.Store(stream(h[0], h[1]))
				w.new.Store(stream(h[0], h[1]))
				if got := w.listen("/read/events"); got != "data: 1\n" {
					t.Errorf("the user got %q", got)
				}
			})
		}
	}
}

// Someone who listens all day must not stop the database switch, but a request
// that may still write has to.
func TestOpenStreamsDontStopASwitch(t *testing.T) {
	for path, want := range map[string]string{"/read/events": "drained", "/unknown/events": "draining"} {
		t.Run(path, func(t *testing.T) {
			w := setup(t, 100, 0)
			w.new.Store(stream("Content-Type", "text/event-stream"))
			if got := w.listen(path); got != "data: 1\n" {
				t.Fatalf("the user got %q", got)
			}
			w.update(func(c *routing.Config) {
				c.Hold = &migration.Hold{ID: "h", Limit: migration.Duration(time.Minute)}
			})
			if _, _, state := w.p.gate.current(); state != want {
				t.Errorf("the proxy is %s, want %s", state, want)
			}
			w.update(func(c *routing.Config) { c.Hold = nil })
		})
	}
}

// How long a stream stays open depends on the user and not on the service.
func TestStreamsCountUntilTheyBegin(t *testing.T) {
	a := &attempt{start: time.Now().Add(-time.Hour), lasted: time.Hour, answered: 5 * time.Millisecond}
	if a.took() != 5*time.Millisecond {
		t.Errorf("a stream took %s", a.took())
	}
	if a.answered = 0; a.took() < time.Hour {
		t.Errorf("an ordinary answer took %s", a.took())
	}
}
