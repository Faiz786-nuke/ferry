package proxy

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ferry/internal/httpx"
	"ferry/internal/migration"
	"ferry/internal/routing"

	"github.com/prometheus/client_golang/prometheus"
)

type answer struct{ body string }

func (a answer) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"Content-Type": {"application/json"}},
		ContentLength: int64(len(a.body)), Body: io.NopCloser(strings.NewReader(a.body)), Request: r}, nil
}

// BenchmarkProxy measures what Ferry itself does for a request, without a
// network, set up the way ferry-proxy does it. Run it with
// go test -run '^$' -bench Proxy ./internal/proxy
func BenchmarkProxy(b *testing.B) {
	log := slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{ReplaceAttr: httpx.Redact})).With("component", "ferry-proxy")
	for _, c := range []struct {
		name           string
		weight, shadow int
	}{{"old", 0, 0}, {"compared", 0, 100}, {"new", 100, 0}} {
		b.Run(c.name, func(b *testing.B) {
			p := New(Options{Log: log, Metrics: prometheus.NewRegistry()})
			defer p.Close()
			p.setTransport(answer{`{"id":1,"item":"` + strings.Repeat("x", 400) + `"}`})
			routes := []migration.Route{}
			for i := range 20 {
				routes = append(routes, migration.Route{Method: "GET", Path: fmt.Sprintf("/v1/thing%d/{id}", i), ReadOnly: true})
			}
			p.Apply(routing.Config{MigrationID: "m", Version: 1, LegacyURL: "http://old:1", CandidateURL: "http://new:1", Weight: c.weight, ShadowPercent: c.shadow,
				Fallback: true, Routes: routes, Breaker: routing.Breaker{Window: time.Minute, MinRequests: 100, MaxErrorRatio: .01}, Measure: "during"})
			b.ReportAllocs()
			for b.Loop() {
				r := httptest.NewRequest("GET", "/v1/thing15/42?x=1", nil)
				r.Header.Set("User-Agent", "bench")
				w := httptest.NewRecorder()
				if p.ServeHTTP(w, r); w.Code != 200 {
					b.Fatal(w.Code)
				}
			}
		})
	}
}
