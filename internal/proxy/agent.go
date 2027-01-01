package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ferry/internal/perf"
	"ferry/internal/routing"
	"ferry/internal/store"
	"ferry/internal/trail"
)

// Agent keeps a proxy in step with the control plane.
type Agent struct {
	Proxy                                 *Proxy
	ControlURL, Token, Project, Migration string
	ProxyID                               string
	// CacheFile holds the last config, so a restart works without the control plane.
	CacheFile string
	Client    *http.Client
	seq       int64
	unsent    []measurement
	trails    []trail.Record
	measured  time.Time // when the last measurement ended
	version   int64
}

// measurement waits to be sent.
type measurement struct {
	perf.Message
	ended time.Time
}

const measureEvery = 5 * time.Second

// Run blocks until the context ends, then says goodbye.
func (a *Agent) Run(ctx context.Context) {
	a.seq = time.Now().UnixNano() // stays unique if a proxy restarts with the same ID
	a.loadCache()
	a.measured = time.Now()
	go a.follow(ctx)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var unsent []store.Report
	for {
		select {
		case <-ctx.Done():
			bye, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			a.measure(bye, true) // first, because the last report removes this proxy
			r := a.report()
			r.Leaving = true
			a.trail(bye)
			_ = a.send(bye, "report", r)
			return
		case <-tick.C:
		case <-a.Proxy.gate.changed:
		}
		// Results that couldn't be delivered are kept and sent later in order.
		if unsent = append(unsent, a.report()); len(unsent) > 300 {
			unsent = unsent[1:]
		}
		for len(unsent) > 0 {
			sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := a.send(sctx, "report", unsent[0])
			cancel()
			if err != nil {
				a.Proxy.Log.Warn("report not delivered", "err", err)
				// One report that is refused must not hold back all later ones.
				if r := (*refused)(nil); errors.As(err, &r) && (r.status == 400 || r.status == 422) {
					unsent = unsent[1:]
					continue
				}
				break
			}
			unsent = unsent[1:]
		}
		if len(unsent) == 0 { // reports matter more
			a.measure(ctx, false)
			a.trail(ctx)
		}
	}
}

// trail sends the requests worth a look. Like measurements, they are for people
// only, so old ones are dropped when they can't be delivered.
func (a *Agent) trail(ctx context.Context) {
	a.trails = append(a.trails, a.Proxy.trails.take()...)
	a.trails = a.trails[max(0, len(a.trails)-5*trail.MaxMessage):]
	for len(a.trails) > 0 {
		n := min(len(a.trails), trail.MaxMessage)
		sctx, cancel := context.WithTimeout(ctx, time.Second)
		err := a.send(sctx, "requests", trail.Message{ProxyID: a.ProxyID, Sent: time.Now(), Requests: a.trails[:n]})
		cancel()
		if r := (*refused)(nil); err != nil && (!errors.As(err, &r) || r.status >= 500 || r.status == http.StatusTooManyRequests) {
			return
		} else if err != nil { // also a control plane from before this existed
			a.Proxy.Log.Debug("requests not delivered", "err", err)
		}
		a.trails = a.trails[n:]
	}
}

// measure sends how long requests took. Nothing depends on it but a report for
// people, so it is dropped rather than ever getting in the way.
func (a *Agent) measure(ctx context.Context, all bool) {
	version := a.version
	if cfg, _, _ := a.Proxy.gate.current(); cfg != nil {
		version = cfg.Version
	}
	now := time.Now()
	if all || version != a.version || now.Sub(a.measured) >= measureEvery {
		if rows := a.Proxy.stats.takePerformance(); len(rows) > 0 {
			a.seq++
			a.unsent = append(a.unsent, measurement{perf.Message{ProxyID: a.ProxyID, Seq: a.seq, Seconds: now.Sub(a.measured).Seconds(), Rows: rows}, now})
			a.unsent = a.unsent[max(0, len(a.unsent)-60):]
		}
		a.measured, a.version = now, version
	}
	for len(a.unsent) > 0 {
		m := a.unsent[0]
		m.Ago = time.Since(m.ended).Seconds()
		sctx, cancel := context.WithTimeout(ctx, time.Second)
		err := a.send(sctx, "performance", m.Message)
		cancel()
		if r := (*refused)(nil); err != nil && (!errors.As(err, &r) || r.status >= 500 || r.status == http.StatusTooManyRequests) {
			return
		} else if err != nil {
			a.Proxy.Log.Warn("performance not delivered", "err", err)
		}
		a.unsent = a.unsent[1:]
	}
}

func (a *Agent) report() store.Report {
	a.seq++
	cfg, hold, state := a.Proxy.gate.current()
	r := store.Report{ProxyID: a.ProxyID, Seq: a.seq, HoldID: hold, HoldState: state}
	if cfg != nil {
		r.ConfigVersion = cfg.Version
	}
	a.Proxy.stats.take(&r)
	return r
}

func (a *Agent) url(what string, q url.Values) string {
	q.Set("migration", a.Migration)
	return strings.TrimSuffix(a.ControlURL, "/") + "/v1/projects/" + url.PathEscape(a.Project) + "/proxy/" + what + "?" + q.Encode()
}

func (a *Agent) do(req *http.Request) ([]byte, error) {
	req.Header.Set("Authorization", "Bearer "+a.Token)
	res, err := a.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode/100 != 2 {
		return nil, &refused{res.StatusCode, string(b[:min(len(b), 300)])}
	}
	return b, err
}

// refused is an answer other than success.
type refused struct {
	status int
	body   string
}

func (e *refused) Error() string {
	return fmt.Sprintf("control plane answered %d: %s", e.status, e.body)
}

func (a *Agent) send(ctx context.Context, what string, r any) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.url(what, url.Values{}), bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	_, err = a.do(req)
	return err
}

func (a *Agent) follow(ctx context.Context) {
	wait := 100 * time.Millisecond
	for ctx.Err() == nil {
		version := int64(0)
		if cfg, _, _ := a.Proxy.gate.current(); cfg != nil {
			version = cfg.Version
		}
		if err := a.poll(ctx, version); err != nil {
			if ctx.Err() == nil {
				a.Proxy.Log.Warn("control plane unreachable, keeping the last config", "err", err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(wait):
			}
			wait = min(wait*2, 2*time.Second)
			continue
		}
		wait = 100 * time.Millisecond
	}
}

func (a *Agent) poll(ctx context.Context, version int64) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.url("config", url.Values{"version": {fmt.Sprint(version)}}), nil)
	if err != nil {
		return err
	}
	b, err := a.do(req)
	if err != nil {
		return err
	}
	var c routing.Config
	if err := json.Unmarshal(b, &c); err != nil {
		return err
	}
	if c.MigrationID != a.Migration || c.LegacyURL == "" {
		return fmt.Errorf("the config is not for this migration")
	}
	if c.Version != version {
		a.Proxy.Apply(c)
		a.saveCache(c)
	}
	return nil
}

func (a *Agent) loadCache() {
	if a.CacheFile == "" {
		return
	}
	b, err := os.ReadFile(a.CacheFile)
	if err != nil {
		return
	}
	var c routing.Config
	if json.Unmarshal(b, &c) == nil && c.MigrationID == a.Migration && c.LegacyURL != "" {
		c.Hold = nil // a hold from before a restart is over
		a.Proxy.Apply(c)
	}
}

func (a *Agent) saveCache(c routing.Config) {
	if a.CacheFile == "" {
		return
	}
	b, err := json.Marshal(c)
	if err == nil {
		tmp := a.CacheFile + ".tmp"
		if err = os.MkdirAll(filepath.Dir(a.CacheFile), 0o700); err == nil {
			if err = os.WriteFile(tmp, b, 0o600); err == nil {
				err = os.Rename(tmp, a.CacheFile)
			}
		}
	}
	if err != nil {
		a.Proxy.Log.Warn("config not cached", "err", err)
	}
}
