// Package proxy carries user traffic and decides, per request, which service
// answers it.
package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ferry/internal/compare"
	"ferry/internal/httpx"
	"ferry/internal/migration"
	"ferry/internal/routing"
	"ferry/internal/trail"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// maxBuffer limits what is kept in memory for a comparison or a retry.
const maxBuffer = 1 << 20

// Options configures a proxy.
type Options struct {
	Log     *slog.Logger
	Metrics prometheus.Registerer
	Trusted httpx.Trusted
	// Record receives requests for later replay with "ferry verify". Optional.
	Record func(*http.Request, []byte)
	// MirrorWorkers limits how many comparisons run at once.
	MirrorWorkers int
	// Tracing sends spans to a collector. Without one it would be wasted work.
	Tracing bool
}

// Proxy is an http.Handler.
type Proxy struct {
	Options
	gate      *gate
	stats     stats
	trails    keeper
	transport http.RoundTripper
	forward   *httputil.ReverseProxy
	mirrors   chan mirrorJob
	stop      context.CancelFunc
	wg        sync.WaitGroup

	seconds  *prometheus.HistogramVec
	retries  *prometheus.CounterVec
	compares *prometheus.CounterVec
	breaker  prometheus.Gauge
	held     prometheus.Histogram
}

var tracer = otel.Tracer("ferry/proxy")

// New builds a proxy that answers 503 until it gets its first config.
func New(o Options) *Proxy {
	if o.MirrorWorkers == 0 {
		o.MirrorWorkers = 16
	}
	base := &http.Transport{
		DialContext: httpx.Dialer().DialContext, MaxIdleConns: 2000, MaxIdleConnsPerHost: 1000,
		IdleConnTimeout: 60 * time.Second, TLSHandshakeTimeout: 5 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second, ForceAttemptHTTP2: true,
		// The client's own encoding is passed through untouched.
		DisableCompression: true,
	}
	p := &Proxy{Options: o, gate: newGate(), mirrors: make(chan mirrorJob, 256)}
	p.forward = &httputil.ReverseProxy{Rewrite: p.rewrite, ModifyResponse: p.inspect,
		ErrorHandler: p.upstreamError, ErrorLog: slog.NewLogLogger(o.Log.Handler(), slog.LevelDebug),
		BufferPool: &bufferPool{}, FlushInterval: 0}
	p.setTransport(base)
	p.seconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "ferry_proxy_request_seconds", Help: "User request time by service.",
		Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}}, []string{"service", "code"})
	p.retries = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "ferry_proxy_retries_total", Help: "Requests the old service answered after the new one failed."}, []string{"reason"})
	p.compares = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "ferry_proxy_comparisons_total", Help: "Compared responses by result."}, []string{"result"})
	p.breaker = prometheus.NewGauge(prometheus.GaugeOpts{Name: "ferry_proxy_breaker_open", Help: "1 when this proxy stopped using the new service."})
	p.held = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "ferry_proxy_held_seconds", Help: "How long requests waited during a database switch.",
		Buckets: []float64{.05, .1, .25, .5, 1, 2, 3}})
	if o.Metrics != nil {
		o.Metrics.MustRegister(p.seconds, p.retries, p.compares, p.breaker, p.held)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.stop = cancel
	for range o.MirrorWorkers {
		p.wg.Go(func() { p.mirrorLoop(ctx) })
	}
	return p
}

func (p *Proxy) setTransport(t http.RoundTripper) {
	if p.transport = t; p.Tracing {
		p.transport = otelhttp.NewTransport(t)
	}
	p.forward.Transport = p.transport
}

// Close stops background comparisons.
func (p *Proxy) Close() { p.stop(); p.wg.Wait() }

// Apply installs a config if it is newer than the current one.
func (p *Proxy) Apply(c routing.Config) {
	if err := c.Prepare(); err != nil {
		p.Log.Error("config refused: a service has an invalid address", "version", c.Version, "err", err)
		return
	}
	if !p.gate.apply(c) {
		return
	}
	p.stats.begin(c.StepVersion)
	if c.Weight == 0 {
		p.stats.reset()
		p.breaker.Set(0)
	}
	p.Log.Info("config applied", "version", c.Version, "phase", c.Phase, "weight", c.Weight, "hold", c.Hold != nil)
}

// Ready reports whether the proxy has a config.
func (p *Proxy) Ready() bool { c, _, _ := p.gate.current(); return c != nil }

// attempt is the state of one try, passed through the reverse proxy.
type attempt struct {
	target *url.URL
	// mayRetry lets a failure be reported to serve instead of the user.
	mayRetry bool
	// buffer keeps the whole body so that a broken one can still be retried.
	buffer bool
	// capture keeps a copy of the body for a comparison.
	capture *captured

	// leave tells the gate that a switch needn't wait for this request.
	leave func()
	isNew bool // the new service

	connected atomic.Bool
	failed    bool
	reason    string
	status    int
	start     time.Time
	// answered is how long a stream took to begin. Its length says nothing
	// about the speed of a service. Zero for everything else.
	answered time.Duration
	lasted   time.Duration // until the end of the answer
}

// took is the response time that counts for health and performance.
func (a *attempt) took() time.Duration {
	if a.answered > 0 {
		return a.answered
	}
	return a.lasted
}

// streams reports whether an answer arrives bit by bit with no known end, so
// that waiting for all of it would keep it from the user.
func streams(res *http.Response) bool {
	kind, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "text/event-stream", "application/x-ndjson", "application/jsonl", "multipart/x-mixed-replace":
		return true
	}
	return strings.EqualFold(res.Header.Get("X-Accel-Buffering"), "no") // what services already tell nginx
}

type captured struct {
	compare.Response
	buf      bytes.Buffer
	overflow bool
}

type attemptKey struct{}

func attemptOf(ctx context.Context) *attempt { a, _ := ctx.Value(attemptKey{}).(*attempt); return a }

func (p *Proxy) rewrite(pr *httputil.ProxyRequest) {
	a := attemptOf(pr.In.Context())
	pr.SetURL(a.target)
	pr.Out.Host = pr.In.Host
	if len(p.Trusted) > 0 && p.Trusted.ClientIP(pr.In) != (httpx.Trusted{}).ClientIP(pr.In) { // a known balancer: keep its chain
		pr.Out.Header["X-Forwarded-For"] = pr.In.Header["X-Forwarded-For"]
	}
	proto := pr.In.Header.Get("X-Forwarded-Proto")
	host := pr.In.Header.Get("X-Forwarded-Host")
	pr.SetXForwarded()
	if len(p.Trusted) > 0 {
		if proto == "http" || proto == "https" {
			pr.Out.Header.Set("X-Forwarded-Proto", proto)
		}
		if host != "" {
			pr.Out.Header.Set("X-Forwarded-Host", host)
		}
	}
	pr.Out.Header.Set(httpx.RequestIDHeader, httpx.RequestID(pr.In.Context()))
}

var errRetry = errors.New("answer from the old service instead")

// inspect runs before anything is sent to the user.
func (p *Proxy) inspect(res *http.Response) error {
	a := attemptOf(res.Request.Context())
	a.status = res.StatusCode
	if res.Header.Get(httpx.RequestIDHeader) == "" { // so that people can say which request they mean
		defer res.Header.Set(httpx.RequestIDHeader, httpx.RequestID(res.Request.Context()))
	}
	if a.mayRetry && res.StatusCode >= 500 {
		a.reason = "status"
		return errRetry
	}
	if streams(res) {
		a.answered = max(time.Since(a.start), 1)
		if a.capture != nil {
			a.capture.overflow = true // there is no whole answer to compare
		}
		if a.leave != nil {
			a.leave()
		}
		return nil
	}
	if a.buffer && res.ContentLength <= maxBuffer && res.StatusCode != http.StatusSwitchingProtocols {
		head, err := readAll(res.Body, res.ContentLength)
		if err != nil {
			a.reason = "body"
			return errRetry
		}
		res.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), res.Body), res.Body}
	}
	if c := a.capture; c != nil {
		c.Status, c.Header = res.StatusCode, res.Header.Clone()
		res.Body = &tee{ReadCloser: res.Body, c: c}
	}
	return nil
}

// readAll reads up to one byte more than may be kept. A known size saves
// growing the memory step by step.
func readAll(r io.Reader, size int64) ([]byte, error) {
	var b bytes.Buffer
	if size > 0 {
		b.Grow(int(min(size, maxBuffer)) + bytes.MinRead)
	}
	_, err := b.ReadFrom(io.LimitReader(r, maxBuffer+1))
	return b.Bytes(), err
}

type tee struct {
	io.ReadCloser
	c *captured
}

func (t *tee) Read(b []byte) (int, error) {
	n, err := t.ReadCloser.Read(b)
	if t.c.buf.Len()+n > maxBuffer {
		t.c.overflow = true
	} else {
		t.c.buf.Write(b[:n])
	}
	return n, err
}

func (p *Proxy) upstreamError(w http.ResponseWriter, r *http.Request, err error) {
	a := attemptOf(r.Context())
	a.failed = true
	if a.reason == "" {
		a.reason = "connection"
	}
	if a.mayRetry || (!a.connected.Load() && a.reason == "connection" && r.Context().Err() == nil) {
		return // serve decides what to do next; nothing has been sent
	}
	p.writeFailure(w, r, err)
}

func (p *Proxy) writeFailure(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		w.WriteHeader(499) // the user went away
		return
	}
	p.Log.WarnContext(r.Context(), "upstream failed", "err", err)
	w.Header().Set(httpx.RequestIDHeader, httpx.RequestID(r.Context()))
	http.Error(w, "The service is temporarily unavailable.", http.StatusBadGateway)
}

func (p *Proxy) try(w http.ResponseWriter, r *http.Request, a *attempt) {
	a.start = time.Now()
	ctx := context.WithValue(r.Context(), attemptKey{}, a)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		// The transport asks for another connection only when it knows that the
		// previous one, usually a stale pooled one, never carried the request.
		GetConn: func(string) { a.connected.Store(false) },
		GotConn: func(httptrace.GotConnInfo) { a.connected.Store(true) },
	})
	r = r.WithContext(ctx)
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = &unsentBody{ReadCloser: r.Body, a: a}
	}
	p.forward.ServeHTTP(w, r)
	a.lasted = time.Since(a.start)
}

// unsentBody stays open when no connection was made, so another service can
// still receive it.
type unsentBody struct {
	io.ReadCloser
	a *attempt
}

func (b *unsentBody) Close() error {
	if !b.a.connected.Load() {
		return nil
	}
	return b.ReadCloser.Close()
}

// ServeHTTP answers one user request.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	r = httpx.WithRequestID(r)
	var sampled bool
	var span trace.Span
	if p.Tracing {
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		sampled = trace.SpanContextFromContext(ctx).IsSampled()
		ctx, span = tracer.Start(ctx, r.Method, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		r = r.WithContext(ctx)
	} else if h := r.Header.Get("Traceparent"); h != "" {
		var id string
		if id, sampled = trail.Parent(h); id != "" {
			r = r.WithContext(httpx.WithTraceID(r.Context(), id))
		}
	}
	cfg, done, err := p.gate.enter(r.Context())
	if err != nil {
		return // the user went away while waiting
	}
	defer done()
	if cfg == nil {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "The service is starting.", http.StatusServiceUnavailable)
		return
	}
	t := trip{start: start, waited: time.Since(start), route: trail.Unlisted}
	if t.waited > time.Millisecond {
		p.held.Observe(t.waited.Seconds())
	}
	rec := &httpx.Recorder{ResponseWriter: w}
	service := p.serve(rec, r, cfg, done, &t)
	took := time.Since(start)
	kept := p.trails.reason(service, rec.Status, t.waited, took, sampled)
	if kept != "" || t.mirror != nil {
		tr := t.record(r, cfg, service, rec.Status, took)
		tr.Kept = kept
		if t.mirror != nil { // the comparison completes the record
			t.mirror.trail = tr
			p.enqueue(*t.mirror)
		} else {
			p.trails.keep(tr)
		}
	}
	if span != nil {
		span.SetName(r.Method + " " + t.route)
		span.SetAttributes(attribute.String("http.request.method", r.Method), attribute.String("http.route", t.route), attribute.Int("http.response.status_code", rec.Status),
			attribute.String("ferry.request_id", httpx.RequestID(r.Context())), attribute.String("ferry.service", service), attribute.String("ferry.why", t.why),
			attribute.Int64("ferry.version", cfg.Version), attribute.Int64("ferry.waited_us", t.waited.Microseconds()))
		if rec.Status >= 500 {
			span.SetStatus(codes.Error, "")
		}
	}
	p.seconds.WithLabelValues(service, strconv.Itoa(rec.Status)).Observe(took.Seconds())
	p.Log.LogAttrs(r.Context(), slog.LevelInfo, "request", slog.String("method", r.Method), slog.String("path", r.URL.Path),
		slog.Int("status", rec.Status), slog.String("service", service), slog.String("why", t.why), slog.Int64("version", cfg.Version), slog.Int64("bytes", rec.Bytes),
		slog.Int64("ms", took.Milliseconds()))
}

func (p *Proxy) serve(w *httpx.Recorder, r *http.Request, cfg *routing.Config, done func(), t *trip) string {
	legacy, candidate := cfg.Old(), cfg.New()
	route := routing.Match(cfg.Routes, r.Method, r.URL.Path)
	stays := cfg.Stays(route)
	if route == nil {
		route = &migration.Route{}
	} else {
		t.route = route.Path
	}
	// An open stream would keep a database switch waiting for ever. On a route
	// that only reads, it can go on: it writes nothing that could get lost.
	var leave func()
	if route.ReadOnly {
		leave = done
	}
	if p.Record != nil {
		body, ok := bufferBody(r)
		if ok {
			p.Record(r, body)
		}
	}

	if stays { // no comparison, and no effect on the health of the move
		a := &attempt{target: legacy, leave: leave}
		t.why = trail.Stays
		t.add(a)
		p.try(w, r, a)
		if a.failed && w.Status == 0 {
			p.writeFailure(w, r, errors.New(a.reason))
		}
		return "old"
	}
	if !p.useCandidate(r, cfg, t) {
		a := &attempt{target: legacy, leave: leave}
		t.add(a)
		if cfg.ShadowPercent > 0 && route.ReadOnly && r.Method == http.MethodGet && rand.IntN(100) < cfg.ShadowPercent { //nolint:gosec // sampling, not a secret
			a.capture = &captured{}
		}
		p.finish(w, r, cfg, route, a, false)
		if c := a.capture; c != nil && !a.failed && !c.overflow && r.Context().Err() == nil {
			c.Body = c.buf.Bytes()
			t.mirror = &mirrorJob{cfg: cfg, route: route, req: r.Clone(context.WithoutCancel(r.Context())), legacy: c.Response, old: legacy, new: candidate}
		}
		return "old"
	}

	a := &attempt{target: candidate, leave: leave, isNew: true}
	t.add(a)
	if cfg.Fallback {
		a.mayRetry = route.ReadOnly
		a.buffer = route.ReadOnly
		if h := route.IdempotencyHeader; h != "" && r.Header.Get(h) != "" {
			_, a.mayRetry = bufferBody(r)
		}
	}
	p.try(w, r, a)
	gone := r.Context().Err() != nil
	if !gone { // a user who hangs up says nothing about the service
		ok := !a.failed && a.status < 500
		if p.stats.record(cfg, route, true, ok, a.took()) {
			p.breaker.Set(1)
			p.Log.Error("breaker opened: this proxy stopped using the new service", "version", cfg.Version)
			p.gate.poke()
		}
	}
	if !a.failed || w.Status != 0 {
		return "new"
	}
	if gone || !cfg.Fallback {
		p.writeFailure(w, r, errors.New(a.reason))
		return "new"
	}
	// Nothing has reached the user, and either the route allows a second try or
	// the new service never received the request.
	p.retries.WithLabelValues(a.reason).Inc()
	if r.GetBody != nil {
		r.Body, _ = r.GetBody()
	}
	second := &attempt{target: legacy, leave: leave}
	t.add(second)
	p.finish(w, r, cfg, route, second, false)
	return "old_after_retry"
}

// finish makes the last try. Its failure is the user's answer.
func (p *Proxy) finish(w *httpx.Recorder, r *http.Request, cfg *routing.Config, route *migration.Route, a *attempt, candidate bool) {
	p.try(w, r, a)
	if a.failed && w.Status == 0 {
		p.writeFailure(w, r, errors.New(a.reason))
	}
	if r.Context().Err() == nil {
		p.stats.record(cfg, route, candidate, !a.failed && a.status < 500, a.took())
	}
}

func (p *Proxy) useCandidate(r *http.Request, cfg *routing.Config, t *trip) bool {
	switch {
	case cfg.Weight == 0:
		t.why = trail.Nobody
		return false
	case cfg.Fallback && p.stats.isOpen():
		t.why = trail.Stopped
		return false
	case cfg.Weight >= 100:
		t.why = trail.Everyone
		return true
	}
	t.why = trail.Share
	key := ""
	if cfg.Sticky.Header != "" {
		key = r.Header.Get(cfg.Sticky.Header)
	}
	if key == "" && cfg.Sticky.Cookie != "" {
		if c, err := r.Cookie(cfg.Sticky.Cookie); err == nil {
			key = c.Value
		}
	}
	if key == "" {
		key = p.Trusted.ClientIP(r)
	}
	t.position = routing.Bucket(cfg.MigrationID, key)
	return t.position < cfg.Weight
}

// bufferBody makes a small request body repeatable. Large ones are left alone.
func bufferBody(r *http.Request) ([]byte, bool) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, true
	}
	if r.ContentLength > maxBuffer {
		return nil, false
	}
	orig := r.Body
	b, err := io.ReadAll(io.LimitReader(orig, maxBuffer+1))
	if err != nil || len(b) > maxBuffer {
		rest := io.Reader(orig)
		if err != nil {
			rest = errReader{err}
		}
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(b), rest), orig}
		return nil, false
	}
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
	r.Body, _ = r.GetBody()
	return b, true
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

type mirrorJob struct {
	cfg      *routing.Config
	route    *migration.Route
	req      *http.Request
	legacy   compare.Response
	old, new *url.URL
	trail    trail.Record
}

// enqueue never blocks: under load, comparisons are dropped, not users.
func (p *Proxy) enqueue(j mirrorJob) {
	select {
	case p.mirrors <- j:
	default:
		p.compares.WithLabelValues("dropped").Inc()
		p.compared(j, time.Now(), 0, nil)
	}
}

// compared completes the record of a request.
func (p *Proxy) compared(j mirrorJob, began time.Time, tries int, kinds []string) {
	r := j.trail
	if len(kinds) > 0 {
		r.Kept = trail.Differs
	}
	if r.Kept != "" {
		r.Compared = &trail.Comparison{Start: began.Sub(r.At).Microseconds(), Took: time.Since(began).Microseconds(), Tries: tries, Differences: kinds}
		p.trails.keep(r)
	}
}

func (p *Proxy) mirrorLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-p.mirrors:
			p.mirror(ctx, j)
		}
	}
}

// mirror repeats a read on the new service. Data can change between the two
// reads, so a difference only counts if it is still there on fresh reads of both.
func (p *Proxy) mirror(ctx context.Context, j mirrorJob) {
	if cur, _, _ := p.gate.current(); cur == nil || cur.ShadowPercent == 0 {
		p.compared(j, time.Now(), 0, nil)
		return
	}
	began, tries := time.Now(), 0
	rules := compare.Rules{Headers: j.route.CompareHeaders, IgnoreFields: j.route.IgnoreFields, FormFields: j.route.FormFields}
	old, kinds := j.legacy, []string(nil)
	for try := range 3 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(try) * 50 * time.Millisecond):
			}
			var err error
			if old, err = p.fetch(ctx, j.req, j.old); err != nil {
				p.compared(j, began, 0, nil)
				return // the old service is the reference; without it there is no result
			}
		}
		res, err := p.fetch(ctx, j.req, j.new)
		if ctx.Err() != nil {
			return
		}
		tries = try + 1
		if err != nil {
			kinds = []string{"the new service didn't answer"}
			continue
		}
		if kinds = compare.Kinds(old, res, rules); len(kinds) == 0 {
			break
		}
	}
	p.stats.comparison(j.cfg, j.route, kinds)
	p.compared(j, began, tries, kinds)
	if len(kinds) == 0 {
		p.compares.WithLabelValues("same").Inc()
		return
	}
	p.compares.WithLabelValues("different").Inc()
	p.Log.WarnContext(j.req.Context(), "responses differ", "method", j.req.Method, "route", j.route.Path, "difference", strings.Join(kinds, ", "))
}

func (p *Proxy) fetch(ctx context.Context, in *http.Request, target *url.URL) (compare.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out := in.Clone(ctx)
	out.RequestURI, out.Body, out.ContentLength = "", nil, 0
	pr := &httputil.ProxyRequest{In: in, Out: out}
	pr.SetURL(target)
	out.Host = in.Host
	for _, h := range []string{"Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Proxy-Authorization"} {
		out.Header.Del(h)
	}
	out.Header.Set("X-Ferry-Shadow", "1")
	out.Header.Set(httpx.RequestIDHeader, httpx.RequestID(in.Context()))
	res, err := p.transport.RoundTrip(out)
	if err != nil {
		return compare.Response{}, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBuffer+1))
	return compare.Response{Status: res.StatusCode, Header: res.Header, Body: b}, err
}

type bufferPool struct{ pool sync.Pool }

func (b *bufferPool) Get() []byte {
	if v, ok := b.pool.Get().(*[]byte); ok {
		return *v
	}
	return make([]byte, 32<<10)
}
func (b *bufferPool) Put(v []byte) { b.pool.Put(&v) }
