package httpapi

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"ferry/internal/auth"
	"ferry/internal/migration"
	"ferry/internal/store"
)

// A proxy hears of a change as soon as it is saved, also after the connection
// that carries the news was lost.
func TestProxiesHearOfChangesAtOnce(t *testing.T) {
	e := setup(t, nil)
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = e.srv.Watch(wctx) }()
	t.Cleanup(func() { cancel(); <-done })
	live := func() {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, look := e.srv.changes.wait(); look == lookStep {
				return
			}
			if time.Now().After(end) {
				t.Fatal("not listening")
			}
		}
	}
	m, tok := e.migration(), e.token(auth.Proxy, "o@example.com")
	quickest := func() time.Duration {
		best := time.Hour
		for range 5 {
			saved := make(chan time.Time, 1)
			time.AfterFunc(60*time.Millisecond, func() {
				_, err := e.st.Mutate(ctx, store.Change{ID: m.ID, Actor: "t", Action: "t", Apply: func(*migration.Migration) error { return nil }})
				if err != nil {
					t.Error(err)
				}
				saved <- time.Now()
			})
			_, body := e.req("GET", fmt.Sprintf("/v1/projects/%s/proxy/config?migration=%s&version=%d", e.project.ID, m.ID, m.Version), tok, "")
			best = min(best, time.Since(<-saved))
			m.Version++
			if !strings.Contains(body, fmt.Sprintf(`"version":%d`, m.Version)) {
				t.Fatalf("got %s", body)
			}
		}
		return best
	}
	live()
	if d := quickest(); d > 30*time.Millisecond {
		t.Errorf("heard after %s", d)
	}
	if n := e.db.Value(t, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname=current_database() AND query='LISTEN ferry_changed'`); n != "1" {
		t.Fatalf("%s connections listen", n)
	}
	for _, look := e.srv.changes.wait(); look == lookStep; _, look = e.srv.changes.wait() {
		time.Sleep(time.Millisecond)
	}
	if d := quickest(); d > time.Second { // by looking often, or listening again
		t.Errorf("without the connection, heard after %s", d)
	}
	live()
}
