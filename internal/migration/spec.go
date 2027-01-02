// Package migration holds the migration model and the rules that decide when a
// migration may move forward. It performs no I/O, so every rule is testable.
package migration

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Spec is what an operator configures. It is immutable once a migration starts.
type Spec struct {
	Legacy    Upstream `json:"legacy"`
	Candidate Upstream `json:"candidate"`
	Routes    []Route  `json:"routes"`
	// UnlistedStayOnOld keeps requests that match no route on the old service.
	// Use it when the new service has only some of the routes.
	UnlistedStayOnOld bool `json:"unlisted_stay_on_old,omitempty"`

	Sticky  Sticky    `json:"sticky"`
	Shadow  Shadow    `json:"shadow"`
	Canary  Canary    `json:"canary"`
	Health  Health    `json:"health"`
	Data    *DataMove `json:"data,omitempty"`
	Observe Duration  `json:"observe"`
	// MinProxies is how many proxies must be reporting before traffic moves.
	MinProxies int `json:"min_proxies"`
}

// Upstream is one version of the service.
type Upstream struct {
	URL string `json:"url"`
}

// Route describes requests that need special handling. The first match wins.
// Requests that match no route are treated as writes: never mirrored or retried.
type Route struct {
	Method string `json:"method"`
	// Path uses {name} for one segment and a trailing {name...} for the rest.
	Path string `json:"path"`
	// ReadOnly allows mirroring and retries. It is a promise by the operator.
	ReadOnly bool `json:"read_only"`
	// IdempotencyHeader allows a retry when a request carries this header.
	IdempotencyHeader string `json:"idempotency_header,omitempty"`
	// IgnoreFields lists JSON paths left out of comparisons, such as "items.*.updated_at".
	IgnoreFields []string `json:"ignore_fields,omitempty"`
	// FormFields lists JSON paths whose values change by themselves. Only their
	// type and format are compared.
	FormFields []string `json:"form_fields,omitempty"`
	// CompareHeaders lists response headers that must match.
	CompareHeaders []string `json:"compare_headers,omitempty"`
	// StayOnOld keeps this route on the old service for the whole migration.
	StayOnOld bool `json:"stay_on_old,omitempty"`
}

// PartlyMoved reports whether some requests never leave the old service.
func (s Spec) PartlyMoved() bool {
	return s.UnlistedStayOnOld || slices.ContainsFunc(s.Routes, func(r Route) bool { return r.StayOnOld })
}

// Sticky says how to recognise a returning user. The client address is the fallback.
type Sticky struct {
	Header string `json:"header,omitempty"`
	Cookie string `json:"cookie,omitempty"`
}

// Shadow controls the comparison phase.
type Shadow struct {
	SamplePercent    int      `json:"sample_percent"`
	MinCompared      int64    `json:"min_compared"`
	MaxMismatchRatio float64  `json:"max_mismatch_ratio"`
	MinDuration      Duration `json:"min_duration"`
}

// Canary controls how traffic shifts.
type Canary struct {
	Steps       []int    `json:"steps"`
	StepMinTime Duration `json:"step_min_time"`
	StepMinReqs int64    `json:"step_min_requests"`
}

// Health sets the limits that trigger an automatic rollback.
type Health struct {
	// Window and MinRequests are for response times, and MinRequests also says
	// when the old service has enough results to be compared with.
	Window      Duration `json:"window"`
	MinRequests int64    `json:"min_requests"`
	// MaxErrorRatio is the smallest rise in failed requests that matters. Ferry
	// goes back once the results are strong evidence of a rise, see Evidence.
	MaxErrorRatio   float64 `json:"max_error_ratio"`
	MaxLatencyRatio float64 `json:"max_latency_ratio"`
	// LatencyFloor ignores slowdowns while the new service's p95 is below it.
	LatencyFloor Duration `json:"latency_floor"`
}

// DataMove configures the optional database move. Connection strings are
// references such as "env:FERRY_DSN_SOURCE", never the secret itself.
type DataMove struct {
	SourceRef string `json:"source_ref"`
	TargetRef string `json:"target_ref"`
	// SourceFromTargetRef and TargetFromSourceRef are used by the databases to
	// reach each other, which often needs a different address.
	SourceFromTargetRef string   `json:"source_from_target_ref"`
	TargetFromSourceRef string   `json:"target_from_source_ref"`
	Schemas             []string `json:"schemas"`
	// CandidateURL is the new service connected to the new database.
	CandidateURL string   `json:"candidate_url"`
	MaxLagBytes  int64    `json:"max_lag_bytes"`
	HoldLimit    Duration `json:"hold_limit"`
	// DiskConfirmed records that the operator checked free space on the target.
	DiskConfirmed bool `json:"disk_confirmed"`
}

// MaxHoldLimit is the longest time user requests may ever be held.
const MaxHoldLimit = 3 * time.Second

// Duration is a time.Duration written as "30s" in JSON.
type Duration time.Duration

// D returns the standard library type.
func (d Duration) D() time.Duration { return time.Duration(d) }

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return fmt.Errorf("invalid duration %q", b)
	}
	*d = Duration(v)
	return nil
}

// WithDefaults fills every unset field with a cautious default.
func (s Spec) WithDefaults() Spec {
	def := func(d *Duration, v time.Duration) {
		if *d == 0 {
			*d = Duration(v)
		}
	}
	if s.MinProxies == 0 {
		s.MinProxies = 1
	}
	if s.Shadow.SamplePercent == 0 {
		s.Shadow.SamplePercent = 100
	}
	if s.Shadow.MinCompared == 0 {
		s.Shadow.MinCompared = 1000
	}
	def(&s.Shadow.MinDuration, 10*time.Minute)
	if len(s.Canary.Steps) == 0 {
		s.Canary.Steps = []int{1, 5, 25, 50, 100}
	}
	def(&s.Canary.StepMinTime, 10*time.Minute)
	if s.Canary.StepMinReqs == 0 {
		s.Canary.StepMinReqs = 100
	}
	def(&s.Health.Window, time.Minute)
	if s.Health.MinRequests == 0 {
		s.Health.MinRequests = 20
	}
	if s.Health.MaxErrorRatio == 0 {
		s.Health.MaxErrorRatio = 0.01
	}
	if s.Health.MaxLatencyRatio == 0 {
		s.Health.MaxLatencyRatio = 2
	}
	def(&s.Health.LatencyFloor, 50*time.Millisecond)
	def(&s.Observe, 24*time.Hour)
	if s.Data != nil {
		d := *s.Data
		if len(d.Schemas) == 0 {
			d.Schemas = []string{"public"}
		}
		if d.MaxLagBytes == 0 {
			d.MaxLagBytes = 1 << 20
		}
		if d.SourceFromTargetRef == "" {
			d.SourceFromTargetRef = d.SourceRef
		}
		if d.TargetFromSourceRef == "" {
			d.TargetFromSourceRef = d.TargetRef
		}
		def(&d.HoldLimit, MaxHoldLimit)
		s.Data = &d
	}
	return s
}

var (
	methodRe = regexp.MustCompile(`^[A-Z]{3,10}$`)
	pathRe   = regexp.MustCompile(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/{}-]*$`)
	headerRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	fieldRe  = regexp.MustCompile(`^[A-Za-z0-9_*$-]+(\.[A-Za-z0-9_*$-]+)*$`)
	schemaRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	refRe    = regexp.MustCompile(`^(env:FERRY_DSN_[A-Z0-9_]{1,64}|file:[A-Za-z0-9_-][A-Za-z0-9._-]{0,127})$`)
)

// Validate reports every problem at once so that an operator can fix them together.
func (s Spec) Validate() error {
	var errs []error
	bad := func(field, format string, a ...any) {
		errs = append(errs, &FieldError{Field: field, Message: fmt.Sprintf(format, a...)})
	}
	checkURL := func(field, raw string) {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
			u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			bad(field, "must be an http or https address without credentials or a query")
		}
	}
	checkHeader := func(field, h string) {
		if h != "" && !headerRe.MatchString(h) {
			bad(field, "is not a valid name")
		}
	}
	between := func(field string, d Duration, lo, hi time.Duration) {
		if d.D() < lo || d.D() > hi {
			bad(field, "must be between %s and %s", lo, hi)
		}
	}
	ratio := func(field string, v float64) {
		if !(v >= 0 && v <= 1) {
			bad(field, "must be between 0 and 1")
		}
	}

	checkURL("legacy.url", s.Legacy.URL)
	checkURL("candidate.url", s.Candidate.URL)
	if s.Legacy.URL != "" && s.Legacy.URL == s.Candidate.URL {
		bad("candidate.url", "must differ from legacy.url")
	}
	if s.MinProxies < 1 || s.MinProxies > 100 {
		bad("min_proxies", "must be between 1 and 100")
	}
	if len(s.Routes) > 500 {
		bad("routes", "must have at most 500 entries")
	}
	readOnly := false
	for i, r := range s.Routes {
		f := fmt.Sprintf("routes[%d]", i)
		if !methodRe.MatchString(r.Method) {
			bad(f+".method", "must be an uppercase HTTP method")
		}
		if len(r.Path) > 512 || !pathRe.MatchString(r.Path) || !validPattern(r.Path) {
			bad(f+".path", "is not a valid path pattern")
		}
		if r.ReadOnly && r.Method != "GET" && r.Method != "HEAD" {
			bad(f+".read_only", "is only allowed for GET and HEAD")
		}
		readOnly = readOnly || (r.ReadOnly && r.Method == "GET" && !r.StayOnOld)
		checkHeader(f+".idempotency_header", r.IdempotencyHeader)
		for _, h := range r.CompareHeaders {
			checkHeader(f+".compare_headers", h)
		}
		for name, paths := range map[string][]string{".ignore_fields": r.IgnoreFields, ".form_fields": r.FormFields} {
			for _, p := range paths {
				if len(p) > 256 || !fieldRe.MatchString(p) {
					bad(f+name, "has an invalid path")
				}
			}
		}
	}
	if !readOnly {
		bad("routes", "need at least one read-only GET route that moves, to compare the services")
	}
	checkHeader("sticky.header", s.Sticky.Header)
	checkHeader("sticky.cookie", strings.ReplaceAll(s.Sticky.Cookie, "_", "-"))
	if s.Shadow.SamplePercent < 1 || s.Shadow.SamplePercent > 100 {
		bad("shadow.sample_percent", "must be between 1 and 100")
	}
	if s.Shadow.MinCompared < 1 {
		bad("shadow.min_compared", "must be at least 1")
	}
	ratio("shadow.max_mismatch_ratio", s.Shadow.MaxMismatchRatio)
	between("shadow.min_duration", s.Shadow.MinDuration, time.Second, 30*24*time.Hour)
	if n := len(s.Canary.Steps); n == 0 || n > 20 || s.Canary.Steps[n-1] != 100 {
		bad("canary.steps", "must have 1 to 20 values and end at 100")
	}
	for i, p := range s.Canary.Steps {
		if p < 1 || p > 100 || (i > 0 && p <= s.Canary.Steps[i-1]) {
			bad("canary.steps", "must increase from 1 to 100")
			break
		}
	}
	between("canary.step_min_time", s.Canary.StepMinTime, time.Second, 30*24*time.Hour)
	if s.Canary.StepMinReqs < 1 {
		bad("canary.step_min_requests", "must be at least 1")
	}
	between("health.window", s.Health.Window, 2*time.Second, time.Hour)
	if s.Health.MinRequests < 1 {
		bad("health.min_requests", "must be at least 1")
	}
	ratio("health.max_error_ratio", s.Health.MaxErrorRatio)
	if !(s.Health.MaxLatencyRatio >= 1 && s.Health.MaxLatencyRatio <= 100) {
		bad("health.max_latency_ratio", "must be between 1 and 100")
	}
	between("health.latency_floor", s.Health.LatencyFloor, 0, time.Minute)
	between("observe", s.Observe, time.Second, 90*24*time.Hour)

	if d := s.Data; d != nil {
		if s.PartlyMoved() {
			bad("data", "can't move while some routes stay on the old service, because the two services would use different databases")
		}
		for f, ref := range map[string]string{
			"data.source_ref": d.SourceRef, "data.target_ref": d.TargetRef,
			"data.source_from_target_ref": d.SourceFromTargetRef,
			"data.target_from_source_ref": d.TargetFromSourceRef,
		} {
			if !refRe.MatchString(ref) || strings.Contains(ref, "..") {
				bad(f, "must be env:FERRY_DSN_<NAME> or file:<name>, not a connection string")
			}
		}
		if d.SourceRef == d.TargetRef {
			bad("data.target_ref", "must differ from data.source_ref")
		}
		if len(d.Schemas) == 0 || len(d.Schemas) > 50 {
			bad("data.schemas", "must have 1 to 50 entries")
		}
		for _, n := range d.Schemas {
			if !schemaRe.MatchString(n) || n == "ferry" || strings.HasPrefix(n, "pg_") {
				bad("data.schemas", "has an invalid schema name")
			}
		}
		checkURL("data.candidate_url", d.CandidateURL)
		if d.CandidateURL == s.Candidate.URL || d.CandidateURL == s.Legacy.URL {
			bad("data.candidate_url", "must be separate instances connected to the new database")
		}
		between("data.hold_limit", d.HoldLimit, 500*time.Millisecond, MaxHoldLimit)
		if d.MaxLagBytes < 1 {
			bad("data.max_lag_bytes", "must be at least 1")
		}
		if !d.DiskConfirmed {
			bad("data.disk_confirmed", "must be true: check that the new database has enough free space")
		}
	}
	return errors.Join(errs...)
}

func validPattern(p string) bool {
	segs := strings.Split(p, "/")[1:]
	for i, s := range segs {
		if !strings.ContainsAny(s, "{}") {
			continue
		}
		name, ok := strings.CutPrefix(s, "{")
		if !ok {
			return false
		}
		if name, ok = strings.CutSuffix(name, "}"); !ok {
			return false
		}
		if rest, multi := strings.CutSuffix(name, "..."); multi {
			if i != len(segs)-1 {
				return false
			}
			name = rest
		}
		if name == "" || strings.ContainsAny(name, "{}.") {
			return false
		}
	}
	return true
}

// FieldError is a validation problem that is safe to show to the caller.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e *FieldError) Error() string { return e.Field + " " + e.Message }

// FieldErrors flattens a joined validation error.
func FieldErrors(err error) []*FieldError {
	var fe *FieldError
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		var out []*FieldError
		for _, e := range j.Unwrap() {
			out = append(out, FieldErrors(e)...)
		}
		return out
	}
	if errors.As(err, &fe) {
		return []*FieldError{fe}
	}
	return nil
}
