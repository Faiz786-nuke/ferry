// Package httpx has HTTP pieces shared by the control plane and the proxy.
package httpx

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"

	"ferry/internal/trail"

	"go.opentelemetry.io/otel/trace"
)

// RequestIDHeader carries the request ID between services.
const RequestIDHeader = "X-Request-Id"

type ctxKey struct{}
type traceKey struct{}

// WithTraceID remembers the trace that the caller is in, for the logs.
func WithTraceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, traceKey{}, id)
}

// TraceID returns the ID that other systems know this request by, or nothing.
func TraceID(ctx context.Context) string {
	if sc := trace.SpanContextFromContext(ctx); sc.HasTraceID() {
		return sc.TraceID().String()
	}
	id, _ := ctx.Value(traceKey{}).(string)
	return id
}

// WithNewID gives an ID to work that no request started.
func WithNewID(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKey{}, rand.Text())
}

// RequestID returns the ID of the current request.
func RequestID(ctx context.Context) string { id, _ := ctx.Value(ctxKey{}).(string); return id }

// WithRequestID keeps a well-formed incoming ID or creates one.
func WithRequestID(r *http.Request) *http.Request {
	id := r.Header.Get(RequestIDHeader)
	if !trail.ValidID(id) {
		id = rand.Text()
	}
	r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, id))
	return r
}

// Logger writes structured JSON to standard output.
func Logger(component string) *slog.Logger {
	level := slog.LevelInfo
	_ = level.UnmarshalText([]byte(os.Getenv("FERRY_LOG_LEVEL")))
	return slog.New(Handler(os.Stdout, level)).With("component", component)
}

// Handler writes logs as JSON, without credentials. Every line that belongs to
// a request, or to a step of the worker, gets its ID.
func Handler(w io.Writer, level slog.Leveler) slog.Handler {
	return handler{slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level, ReplaceAttr: Redact})}
}

type handler struct{ slog.Handler }

func (h handler) Handle(ctx context.Context, r slog.Record) error {
	if id := RequestID(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	if id := TraceID(ctx); id != "" {
		r.AddAttrs(slog.String("trace_id", id))
	}
	return h.Handler.Handle(ctx, r)
}
func (h handler) WithAttrs(as []slog.Attr) slog.Handler { return handler{h.Handler.WithAttrs(as)} }
func (h handler) WithGroup(name string) slog.Handler    { return handler{h.Handler.WithGroup(name)} }

var (
	secretKeyRe = regexp.MustCompile(`(?i)(password|secret|token|authorization|cookie|dsn)`)
	urlCredRe   = regexp.MustCompile(`://[^/\s@]+@`)
	pwPairRe    = regexp.MustCompile(`(?i)(password=)('[^']*'|\S+)`)
	ferryTokRe  = regexp.MustCompile(`ferry_[A-Za-z0-9_-]{43}`)
)

// Redact removes credentials from log attributes as a last line of defence.
func Redact(_ []string, a slog.Attr) slog.Attr {
	if secretKey(a.Key) {
		return slog.String(a.Key, "[redacted]")
	}
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(Scrub(a.Value.String()))
	case slog.KindAny:
		if err, ok := a.Value.Any().(error); ok {
			a.Value = slog.StringValue(Scrub(err.Error()))
		}
	}
	return a
}

// secretKey does what secretKeyRe does, without running it for every field of
// every log line. That was half of the work that a proxy did for a request.
func secretKey(k string) bool {
	for i, c := range []byte(k) {
		if c >= 0x80 { // letters such as the long s, which the expression folds
			return secretKeyRe.MatchString(k)
		}
		switch c | 0x20 {
		case 'p', 's', 't', 'a', 'c', 'd':
			for _, w := range [...]string{"password", "secret", "token", "authorization", "cookie", "dsn"} {
				if len(k)-i >= len(w) && strings.EqualFold(k[i:i+len(w)], w) {
					return true
				}
			}
		}
	}
	return false
}

// Scrub removes credentials from text. Each expression runs only on text that
// has what it always needs.
func Scrub(s string) string {
	if strings.Contains(s, "://") {
		s = urlCredRe.ReplaceAllString(s, "://[redacted]@")
	}
	if strings.Contains(s, "=") {
		s = pwPairRe.ReplaceAllString(s, "${1}[redacted]")
	}
	if strings.Contains(s, "ferry_") {
		s = ferryTokRe.ReplaceAllString(s, "[redacted]")
	}
	return s
}

// Recorder remembers the status and size of a response.
type Recorder struct {
	http.ResponseWriter
	Status int
	Bytes  int64
}

// WriteHeader implements http.ResponseWriter.
func (r *Recorder) WriteHeader(code int) {
	if r.Status == 0 && code >= 200 {
		r.Status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *Recorder) Write(b []byte) (int, error) {
	if r.Status == 0 {
		r.Status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.Bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the original writer.
func (r *Recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Trusted lists networks whose X-Forwarded-For header is believed.
type Trusted []netip.Prefix

// ParseTrusted reads a comma-separated list of networks.
func ParseTrusted(s string) (Trusted, error) {
	var t Trusted
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, err
		}
		t = append(t, p)
	}
	return t, nil
}

func (t Trusted) has(a netip.Addr) bool {
	for _, p := range t {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ClientIP returns the nearest address that isn't a trusted load balancer.
func (t Trusted) ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.Unmap()
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0 && t.has(ip); i-- {
		next, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		ip = next.Unmap()
	}
	return ip.String()
}

// AllowedUpstream reports whether an address may be used as a service. Patterns
// are host:port globs such as "*.internal:8080". An empty list allows nothing.
func AllowedUpstream(patterns []string, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return false
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && forbiddenIP(ip) {
		return false
	}
	hp := strings.ToLower(net.JoinHostPort(u.Hostname(), port))
	for _, p := range patterns {
		if ok, _ := path.Match(strings.ToLower(p), hp); ok {
			return true
		}
	}
	return false
}

// Link-local addresses serve cloud credentials and are never a real upstream.
func forbiddenIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() || ip == netip.MustParseAddr("fd00:ec2::254")
}

// ErrForbiddenAddress is returned when a name resolves to a forbidden address.
var ErrForbiddenAddress = errors.New("address is not allowed")

// Dialer checks the resolved address, so DNS tricks can't bypass the allowlist.
func Dialer() *net.Dialer {
	return &net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || forbiddenIP(ap.Addr()) {
				return ErrForbiddenAddress
			}
			return nil
		}}
}

// Serve runs a server until the context ends, then lets requests finish.
func Serve(ctx context.Context, srv *http.Server, grace time.Duration) error {
	return serve(ctx, srv, grace, srv.Serve)
}

// ServeTLS is Serve with a certificate.
func ServeTLS(ctx context.Context, srv *http.Server, grace time.Duration, cert, key string) error {
	return serve(ctx, srv, grace, func(ln net.Listener) error { return srv.ServeTLS(ln, cert, key) })
}

func serve(ctx context.Context, srv *http.Server, grace time.Duration, run func(net.Listener) error) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", srv.Addr)
	if err != nil {
		return err
	}
	errs := make(chan error, 1)
	go func() { errs <- run(ln) }()
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	return srv.Shutdown(sctx)
}
