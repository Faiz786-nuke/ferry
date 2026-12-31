// Package replay records requests and repeats them against two versions of a
// service, to compare what they answer. It is how writes are tested safely.
package replay

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"ferry/internal/compare"
	"ferry/internal/migration"
	"ferry/internal/routing"
)

// Request is one line of a recording.
type Request struct {
	Method string            `json:"method"`
	Path   string            `json:"path"`
	Header map[string]string `json:"header,omitempty"`
	Body   []byte            `json:"body,omitempty"`
}

// Recorder writes requests to a file. Bodies may hold personal data, so
// recording is off by default and the file is readable by its owner only.
type Recorder struct {
	mu   sync.Mutex
	f    *os.File
	left int64
}

// NewRecorder appends to a file until it has grown by limit bytes.
func NewRecorder(path string, limit int64) (*Recorder, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // chosen by the operator
	return &Recorder{f: f, left: limit}, err
}

// Headers that identify or authenticate people are never recorded.
var kept = []string{"Content-Type", "Accept", "Accept-Language", "Idempotency-Key"}

// Record stores one request.
func (r *Recorder) Record(req *http.Request, body []byte) {
	rec := Request{Method: req.Method, Path: req.URL.RequestURI(), Body: body, Header: map[string]string{}}
	for _, h := range kept {
		if v := req.Header.Get(h); v != "" {
			rec.Header[h] = v
		}
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.left -= int64(len(b)) + 1; r.left >= 0 {
		_, _ = r.f.Write(append(b, '\n'))
	}
}

// Close finishes the recording.
func (r *Recorder) Close() error { return r.f.Close() }

// Report is the outcome of a replay.
type Report struct {
	Requests    int      `json:"requests"`
	Different   int      `json:"different"`
	Differences []string `json:"differences"`
}

// Timeout is how long a service may take for one answer.
const Timeout = 30 * time.Second

// NewTransport sends requests without looking at the answers. An http.Client
// reports no answer if it can't read the address of a redirect, even if it isn't
// told to follow it, and so would hide what a service said.
func NewTransport() *http.Transport { return http.DefaultTransport.(*http.Transport).Clone() }

// Run sends each recorded request to both services, in order, and compares.
func Run(ctx context.Context, in io.Reader, legacy, candidate string, routes []migration.Route, extra map[string]string) (rep Report, err error) {
	client := NewTransport()
	defer client.CloseIdleConnections()
	send := func(base string, q Request) (compare.Response, error) {
		ctx, cancel := context.WithTimeout(ctx, Timeout)
		defer cancel()
		r, err := http.NewRequestWithContext(ctx, q.Method, strings.TrimSuffix(base, "/")+q.Path, bytes.NewReader(q.Body))
		if err != nil {
			return compare.Response{}, err
		}
		for _, m := range []map[string]string{q.Header, extra} {
			for k, v := range m {
				r.Header.Set(k, v)
			}
		}
		res, err := client.RoundTrip(r)
		if err != nil {
			return compare.Response{}, err
		}
		defer res.Body.Close()
		b, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
		return compare.Response{Status: res.StatusCode, Header: res.Header, Body: b}, err
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 4<<20)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var q Request
		if err := json.Unmarshal(sc.Bytes(), &q); err != nil {
			return rep, fmt.Errorf("line %d: %w", rep.Requests+1, err)
		}
		if !strings.HasPrefix(q.Path, "/") {
			return rep, fmt.Errorf("line %d: the path must start with /", rep.Requests+1)
		}
		rep.Requests++
		var rs [2]compare.Response
		var errs [2]error
		var wg sync.WaitGroup
		for i, base := range []string{legacy, candidate} {
			wg.Go(func() { rs[i], errs[i] = send(base, q) })
		}
		wg.Wait()
		if errs[0] != nil {
			return rep, fmt.Errorf("the old service didn't answer: %w", errs[0])
		}
		var diff string
		if errs[1] != nil {
			diff = "the new service didn't answer"
		} else {
			path, _, _ := strings.Cut(q.Path, "?")
			rules := compare.Rules{Headers: []string{"Content-Type"}}
			if rt := routing.Match(routes, q.Method, path); rt != nil {
				rules.IgnoreFields, rules.FormFields = rt.IgnoreFields, rt.FormFields
				rules.Headers = append(rules.Headers, rt.CompareHeaders...)
			}
			diff = compare.Diff(rs[0], rs[1], rules)
		}
		if diff != "" {
			rep.Different++
			if len(rep.Differences) < 50 {
				rep.Differences = append(rep.Differences, fmt.Sprintf("request %d, %s %s: %s", rep.Requests, q.Method, q.Path, diff))
			}
		}
	}
	return rep, sc.Err()
}
