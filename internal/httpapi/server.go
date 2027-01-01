// Package httpapi serves the control plane: the JSON API, the proxy endpoints,
// sign-in and the dashboard.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"ferry/internal/auth"
	"ferry/internal/httpx"
	"ferry/internal/migration"
	"ferry/internal/ops"
	"ferry/internal/store"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/time/rate"
)

// Config is what the server needs.
type Config struct {
	Store         *store.Store
	Log           *slog.Logger
	Metrics       prometheus.Registerer
	OIDC          *OIDC // nil turns browser sign-in off
	BaseURL       string
	UpstreamAllow []string
	Trusted       httpx.Trusted
	// Rates are requests per second for one address and for one caller.
	IPRate, CallerRate float64
}

// Server implements the control plane.
type Server struct {
	Config
	byIP, byCaller *limiter
	requests       *prometheus.HistogramVec
	limited        prometheus.Counter
	secure         bool
	changes        changes
}

type handler func(w http.ResponseWriter, r *http.Request, c *call) error

// call is the context of one authenticated request.
type call struct {
	who     auth.Principal
	project string
	role    auth.Role
}

// Route is one endpoint. Perm is checked against the caller's role in {project}.
type Route struct {
	Method, Path string
	Perm         auth.Permission
	Page         bool
	h            handler
}

var tracer = otel.Tracer("ferry/control")

// New builds a server.
func New(c Config) *Server {
	if c.IPRate == 0 {
		c.IPRate = 200
	}
	if c.CallerRate == 0 {
		c.CallerRate = 50
	}
	s := &Server{Config: c, byIP: newLimiter(c.IPRate), byCaller: newLimiter(c.CallerRate), secure: strings.HasPrefix(c.BaseURL, "https://")}
	s.requests = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "ferry_control_request_seconds",
		Help: "Control API request time.", Buckets: prometheus.DefBuckets}, []string{"route", "status"})
	s.limited = prometheus.NewCounter(prometheus.CounterOpts{Name: "ferry_control_rate_limited_total", Help: "Requests refused by rate limits."})
	if c.Metrics != nil {
		c.Metrics.MustRegister(s.requests, s.limited)
	}
	return s
}

// Routes lists every endpoint that needs a signed-in caller.
func (s *Server) Routes() []Route {
	const p, m = "/v1/projects/{project}", "/v1/projects/{project}/migrations/{id}"
	return []Route{
		{"GET", "/v1/projects", "", false, s.listProjects},
		{"GET", p + "/migrations", auth.Read, false, s.listMigrations},
		{"POST", p + "/migrations", auth.Operate, false, s.createMigration},
		{"GET", m, auth.Read, false, s.getMigration},
		{"PUT", m, auth.Operate, false, s.updateMigration},
		{"GET", m + "/status", auth.Read, false, s.getStatus},
		{"GET", m + "/events", auth.Read, false, s.listEvents},
		{"GET", m + "/decisions", auth.Read, false, s.listDecisions},
		{"GET", m + "/performance", auth.Read, false, s.getPerformance},
		{"GET", m + "/differences", auth.Read, false, s.getDifferences},
		{"GET", m + "/requests", auth.Read, false, s.listRequests},
		{"GET", m + "/requests/{request}", auth.Read, false, s.getTrail},
		{"GET", m + "/code", auth.Read, false, s.getCode},
		{"PUT", m + "/code", auth.Operate, false, s.saveCode},
		{"POST", m + "/actions", auth.Operate, false, s.act},
		{"DELETE", m + "/proxies/{proxy}", auth.Operate, false, s.forgetProxy},
		{"GET", p + "/events", auth.Read, false, s.listEvents},
		{"GET", p + "/members", auth.Manage, false, s.listMembers},
		{"PUT", p + "/members", auth.Manage, false, s.setMember},
		{"GET", p + "/tokens", auth.Manage, false, s.listTokens},
		{"POST", p + "/tokens", auth.Manage, false, s.createToken},
		{"DELETE", p + "/tokens/{token}", auth.Manage, false, s.revokeToken},
		{"GET", p + "/proxy/config", auth.RunProxy, false, s.proxyConfig},
		{"POST", p + "/proxy/report", auth.RunProxy, false, s.proxyReport},
		{"POST", p + "/proxy/performance", auth.RunProxy, false, s.proxyPerformance},
		{"POST", p + "/proxy/requests", auth.RunProxy, false, s.proxyRequests},

		{"GET", "/{$}", "", true, s.pageProjects},
		{"GET", "/p/{project}", auth.Read, true, s.pageProject},
		{"GET", "/p/{project}/activity", auth.Read, true, s.pageActivity},
		{"GET", "/p/{project}/people", auth.Manage, true, s.pagePeople},
		{"POST", "/p/{project}/people", auth.Manage, true, s.formPeople},
		{"POST", "/p/{project}/migrations", auth.Operate, true, s.formCreate},
		{"GET", "/p/{project}/m/{id}", auth.Read, true, s.pageMigration},
		{"GET", "/p/{project}/m/{id}/decisions", auth.Read, true, s.pageDecisions},
		{"GET", "/p/{project}/m/{id}/performance", auth.Read, true, s.pagePerformance},
		{"GET", "/p/{project}/m/{id}/differences", auth.Read, true, s.pageDifferences},
		{"GET", "/p/{project}/m/{id}/requests", auth.Read, true, s.pageRequests},
		{"GET", "/p/{project}/m/{id}/requests/{request}", auth.Read, true, s.pageTrail},
		{"GET", "/p/{project}/m/{id}/code", auth.Read, true, s.pageCode},
		{"POST", "/p/{project}/m/{id}/actions", auth.Operate, true, s.formAct},
		{"POST", "/logout", "", true, s.logout},
	}
}

// Handler returns the complete HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.Routes() {
		mux.HandleFunc(rt.Method+" "+rt.Path, s.guard(rt))
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.Store.Ping(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("GET /assets/", assets())
	mux.HandleFunc("GET /login", s.pageLogin)
	if s.OIDC != nil {
		mux.HandleFunc("POST /auth/start", s.authStart)
		mux.HandleFunc("GET /auth/callback", s.authCallback)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, strings.HasPrefix(r.URL.Path, "/v1/"), store.ErrNotFound)
	})
	// Rejects cross-site browser requests. Clients that aren't browsers are unaffected.
	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, true, &apiError{Status: 403, Code: "cross_site", Title: "Cross-site request refused"})
	}))
	return s.outer(mux, csrf.Handler(mux))
}

// outer applies to every request, signed in or not.
func (s *Server) outer(mux *http.ServeMux, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		r = httpx.WithRequestID(r)
		_, route := mux.Handler(r) // the pattern, never the raw path
		ctx, span := tracer.Start(otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header)), route, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		r = r.WithContext(ctx)
		rec := &httpx.Recorder{ResponseWriter: w}
		hd := w.Header()
		hd.Set(httpx.RequestIDHeader, httpx.RequestID(r.Context()))
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Referrer-Policy", "same-origin")
		hd.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")
		hd.Set("Cross-Origin-Opener-Policy", "same-origin")
		hd.Set("Cross-Origin-Resource-Policy", "same-origin")
		// Sign-in redirects to the identity provider, which form-action must allow.
		formAction := "'self'"
		if s.OIDC != nil {
			formAction += " " + s.OIDC.Origin
		}
		hd.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; font-src 'self'; form-action "+formAction+"; base-uri 'none'; frame-ancestors 'none'")
		hd.Set("Cache-Control", "no-store")
		if s.secure {
			hd.Set("Strict-Transport-Security", "max-age=31536000")
		}
		defer func() {
			if v := recover(); v != nil {
				s.Log.ErrorContext(r.Context(), "panic", "panic", v, "stack", string(debug.Stack()))
				if rec.Status == 0 {
					s.fail(rec, r, true, errors.New("panic"))
				}
			}
			took := time.Since(start)
			span.SetAttributes(attribute.String("ferry.request_id", httpx.RequestID(r.Context())), attribute.Int("http.response.status_code", rec.Status))
			s.requests.WithLabelValues(route, strconv.Itoa(rec.Status)).Observe(took.Seconds())
			level := slog.LevelInfo
			if route == "GET /healthz" || route == "GET /readyz" || strings.Contains(route, "/proxy/") {
				level = slog.LevelDebug
			}
			s.Log.Log(r.Context(), level, "request", "method", r.Method,
				"route", route, "status", rec.Status, "bytes", rec.Bytes, "ms", took.Milliseconds())
		}()
		if !strings.HasSuffix(route, "z") && !s.byIP.allow(s.Trusted.ClientIP(r)) {
			s.limited.Inc()
			s.fail(rec, r, true, errTooMany)
			return
		}
		h.ServeHTTP(rec, r)
	})
}

// guard authenticates, authorises and limits one route.
func (s *Server) guard(rt Route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		api := !rt.Page
		c := &call{project: r.PathValue("project")}
		var err error
		if c.who, err = s.authenticate(r); err != nil {
			if rt.Page && errors.Is(err, errSignIn) {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			s.fail(w, r, api, err)
			return
		}
		if !s.byCaller.allow(c.who.Label) {
			s.limited.Inc()
			s.fail(w, r, api, errTooMany)
			return
		}
		if rt.Perm != "" {
			if c.role, err = s.Store.RoleIn(r.Context(), c.who, c.project); err != nil {
				s.fail(w, r, api, err)
				return
			}
			if c.role == auth.None { // don't reveal which projects exist
				s.fail(w, r, api, store.ErrNotFound)
				return
			}
			if !c.role.Can(rt.Perm) {
				s.fail(w, r, api, errForbidden)
				return
			}
		}
		if err := rt.h(w, r, c); err != nil {
			s.fail(w, r, api, err)
		}
	}
}

func (s *Server) authenticate(r *http.Request) (auth.Principal, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		tok, ok := auth.BearerToken(h)
		if !ok {
			return auth.Principal{}, errSignIn
		}
		p, err := s.Store.PrincipalByToken(r.Context(), tok)
		if errors.Is(err, store.ErrNotFound) {
			err = errSignIn
		}
		return p, err
	}
	ck, err := r.Cookie(s.cookie("session"))
	if err != nil {
		return auth.Principal{}, errSignIn
	}
	p, err := s.Store.PrincipalBySession(r.Context(), ck.Value)
	if errors.Is(err, store.ErrNotFound) {
		err = errSignIn
	}
	return p, err
}

// apiError follows RFC 9457. Its text is safe to show to callers.
type apiError struct {
	Type      string                  `json:"type"`
	Title     string                  `json:"title"`
	Status    int                     `json:"status"`
	Code      string                  `json:"code"`
	Detail    string                  `json:"detail,omitempty"`
	RequestID string                  `json:"request_id"`
	Fields    []*migration.FieldError `json:"fields,omitempty"`
}

func (e *apiError) Error() string { return e.Title }

var (
	errSignIn    = &apiError{Status: 401, Code: "unauthenticated", Title: "Sign in or send a valid token"}
	errForbidden = &apiError{Status: 403, Code: "forbidden", Title: "Your role doesn't allow this"}
	errTooMany   = &apiError{Status: 429, Code: "rate_limited", Title: "Too many requests"}
)

func badRequest(detail string) error {
	return &apiError{Status: 400, Code: "invalid_request", Title: "The request is not valid", Detail: detail}
}

// fail is the only place that turns errors into responses. Unknown errors are
// logged in full and shown without details.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, api bool, err error) {
	var e apiError
	var known *apiError
	var refused *ops.Refused
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &known):
		e = *known
	case errors.As(err, &refused):
		e = apiError{Status: 409, Code: "not_possible", Title: "Not possible now", Detail: refused.Why}
	case errors.As(err, &tooBig):
		e = apiError{Status: 413, Code: "too_large", Title: "The request is too large"}
	case errors.Is(err, store.ErrNotFound):
		e = apiError{Status: 404, Code: "not_found", Title: "Not found"}
	case errors.Is(err, store.ErrConflict):
		e = apiError{Status: 409, Code: "version_conflict", Title: "Someone else changed this first", Detail: "Reload and try again."}
	case errors.Is(err, store.ErrExists):
		e = apiError{Status: 409, Code: "exists", Title: "That name is already used"}
	case errors.Is(err, store.ErrLastAdmin):
		e = apiError{Status: 409, Code: "last_admin", Title: "A project needs at least one admin"}
	default:
		if fields := migration.FieldErrors(err); fields != nil {
			e = apiError{Status: 422, Code: "invalid_fields", Title: "Some fields are not valid", Fields: fields}
			break
		}
		if r.Context().Err() == nil {
			s.Log.ErrorContext(r.Context(), "request failed", "err", err)
		}
		e = apiError{Status: 500, Code: "internal", Title: "Something went wrong on our side"}
	}
	e.Type, e.RequestID = "about:blank", httpx.RequestID(r.Context())
	if e.Status == 429 {
		w.Header().Set("Retry-After", "1")
	}
	if e.Status == 401 {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	if !api {
		s.render(w, e.Status, "error", view{Title: e.Title, Data: e})
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(e)
}

func reply(w http.ResponseWriter, status int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
	return nil
}

const maxBody = 1 << 20

// decode accepts exactly one JSON value with only known fields.
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	if ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); !strings.EqualFold(strings.TrimSpace(ct), "application/json") {
		return &apiError{Status: 415, Code: "unsupported_type", Title: "Send application/json"}
	}
	return decodeStrict(json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)), v)
}

func decodeStrict(d *json.Decoder, v any) error {
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return err
		}
		return badRequest(strings.TrimPrefix(err.Error(), "json: "))
	}
	if d.More() {
		return badRequest("unexpected data after the JSON value")
	}
	return nil
}

// limiter keeps one token bucket per key and forgets idle keys.
type limiter struct {
	mu    sync.Mutex
	rate  float64
	keys  map[string]*bucket
	sweep time.Time
}

type bucket struct {
	*rate.Limiter
	seen time.Time
}

func newLimiter(perSecond float64) *limiter {
	return &limiter{rate: perSecond, keys: map[string]*bucket{}, sweep: time.Now()}
}

func (l *limiter) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.sweep) > time.Minute {
		for k, b := range l.keys {
			if now.Sub(b.seen) > time.Minute {
				delete(l.keys, k)
			}
		}
		l.sweep = now
	}
	b := l.keys[key]
	if b == nil {
		b = &bucket{Limiter: rate.NewLimiter(rate.Limit(l.rate), max(1, int(l.rate*2)))}
		l.keys[key] = b
	}
	b.seen = now
	return b.Allow()
}
