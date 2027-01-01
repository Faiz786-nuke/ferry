// Package app has the start-up code shared by Ferry's programs.
package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"ferry/internal/httpx"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Version is set at build time.
var Version = "dev"

// Env reads NAME, or the file that NAME_FILE points to. Files are the safer
// choice for secrets because they don't show up in process listings.
func Env(name, def string) (string, error) {
	if p := os.Getenv(name + "_FILE"); p != "" {
		b, err := os.ReadFile(p) //nolint:gosec // the operator chooses this path
		if err != nil {
			return "", fmt.Errorf("%s_FILE can't be read", name)
		}
		return strings.TrimSpace(string(b)), nil
	}
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	return def, nil
}

// Vars reads settings and collects every missing one.
type Vars struct{ errs []error }

// Get reads an optional setting.
func (v *Vars) Get(name, def string) string {
	s, err := Env(name, def)
	if err != nil {
		v.errs = append(v.errs, err)
	}
	return s
}

// Need reads a required setting.
func (v *Vars) Need(name string) string {
	s := v.Get(name, "")
	if s == "" {
		v.errs = append(v.errs, fmt.Errorf("%s is required", name))
	}
	return s
}

// Err reports all problems.
func (v *Vars) Err() error { return errors.Join(v.errs...) }

// Main runs a service with logs, metrics, traces and a clean shutdown.
func Main(name string, run func(ctx context.Context, log *slog.Logger, reg *prometheus.Registry) error) {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	log := httpx.Logger(name)
	slog.SetDefault(log)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	build := prometheus.NewGauge(prometheus.GaugeOpts{Name: "ferry_build_info", Help: "Always 1.", ConstLabels: prometheus.Labels{"component": name, "version": Version}})
	build.Set(1)
	reg.MustRegister(build)
	flush, err := traces(ctx, name)
	if err == nil {
		log.Info("starting", "version", Version)
		err = run(ctx, log, reg)
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = flush(fctx)
	}
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, http.ErrServerClosed) {
		log.Error("stopped", "err", err)
		stop()
		os.Exit(1) //nolint:gocritic // nothing else needs the deferred calls
	}
	log.Info("stopped")
}

func healthcheck() int {
	url := "http://127.0.0.1:9090/healthz"
	if len(os.Args) > 2 {
		url = os.Args[2]
	}
	c := http.Client{Timeout: 2 * time.Second}
	res, err := c.Get(url) //nolint:gosec,noctx // the address comes from the container's own command
	if err != nil {
		return 1
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

// Tracing reports whether there is a collector to send spans to.
func Tracing() bool { return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" }

// SpendMemoryOnSpeed cleans up memory less often. A proxy keeps so little that
// Go would otherwise do so many times a second, and every time some requests
// wait. In a container it still stays clear of the memory limit.
func SpendMemoryOnSpeed() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(400)
	}
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	b, err := os.ReadFile("/sys/fs/cgroup/memory.max")
	if err != nil {
		return
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil { // it can also say "max"
		debug.SetMemoryLimit(n / 10 * 8)
	}
}

// traces turns on OpenTelemetry when the standard variable is set.
func traces(ctx context.Context, name string) (func(context.Context) error, error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	if !Tracing() {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp),
		sdktrace.WithResource(resource.NewSchemaless(attribute.String("service.name", name), attribute.String("service.version", Version))))
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}

// Admin serves metrics and probes on a private port.
func Admin(ctx context.Context, addr string, reg *prometheus.Registry, ready func(context.Context) error) error {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		rctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := ready(rctx); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return httpx.Serve(ctx, &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}, time.Second)
}

// Group runs functions together and stops all of them when one ends.
func Group(ctx context.Context, fns ...func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, len(fns))
	for _, f := range fns {
		go func() { errs <- f(ctx); cancel() }()
	}
	var out error
	for range fns {
		out = errors.Join(out, <-errs)
	}
	return out
}

var unsafeID = regexp.MustCompile(`[^A-Za-z0-9.-]+`)

// InstanceID names this process. Host names can hold almost anything, so
// everything except letters, digits, dots and dashes is replaced.
func InstanceID() string {
	host, _ := os.Hostname()
	host = unsafeID.ReplaceAllString(host, "-")
	return host[:min(len(host), 80)] + "-" + rand.Text()[:8]
}
