package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"ferry/internal/auth"
	"ferry/internal/proxy"
)

// The real proxy agent must be understood by the real API.
func TestRealAgentIsUnderstood(t *testing.T) {
	e := setup(t, nil)
	m := e.migration()
	p := proxy.New(proxy.Options{Log: slog.New(slog.NewTextHandler(t.Output(), nil))})
	defer p.Close()
	actx, stop := context.WithCancel(ctx)
	a := &proxy.Agent{Proxy: p, ControlURL: e.URL, Token: e.token(auth.Proxy, "o@example.com"), Project: e.project.ID, Migration: m.ID, ProxyID: "host.local-1", Client: http.DefaultClient}
	done := make(chan struct{})
	go func() { a.Run(actx); close(done) }()
	seen := func() int { ps, _ := e.st.Proxies(ctx, m.ID); return len(ps) }
	for end := time.Now().Add(4 * time.Second); seen() == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the proxy never registered")
		}
	}
	stop()
	<-done
	if seen() != 0 {
		t.Fatal("a proxy that left is still registered")
	}
}
