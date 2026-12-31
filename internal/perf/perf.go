// Package perf measures how long requests take on the old and the new service,
// and compares the two.
package perf

import (
	"math"
	"time"
)

// Stage is the part of a migration in which something was measured.
type Stage string

// The stages. Nothing is measured outside of them.
const (
	Before Stage = "before" // the old service answers everything
	During Stage = "during" // both services are in use, or the new one is still on the old database
	After  Stage = "after"  // the move is done, and can still be undone
)

// Buckets grow by the eighth root of two, which is 9%. A time read from them is
// off by less than 5%. The first ends at 50 microseconds, the last at a minute.
const (
	first   = 50.0 // microseconds
	perTwo  = 8
	buckets = 164
)

func bucket(us float64) int {
	if us <= first {
		return 0
	}
	return min(buckets-1, int(math.Ceil(math.Log2(us/first)*perTwo)))
}

// Upper is where a bucket ends.
func Upper(i int) time.Duration {
	return time.Duration(first * math.Exp2(float64(i)/perTwo) * float64(time.Microsecond))
}

// Results are the requests of one service in one stage.
type Results struct {
	Requests int64   `json:"requests"`
	Errors   int64   `json:"errors"`
	TotalUS  int64   `json:"total_us"`
	MaxUS    int64   `json:"max_us"`
	Hist     []int64 `json:"hist"` // ends with the last bucket that isn't empty
}

// Add counts one request.
func (r *Results) Add(ok bool, took time.Duration) {
	us := max(0, took.Microseconds())
	r.Requests++
	if !ok {
		r.Errors++
	}
	r.TotalUS += us
	r.MaxUS = max(r.MaxUS, us)
	r.grow(bucket(float64(took) / float64(time.Microsecond)))
}

func (r *Results) grow(i int) {
	for len(r.Hist) <= i {
		r.Hist = append(r.Hist, 0)
	}
	r.Hist[i]++
}

// Merge adds other results.
func (r *Results) Merge(o Results) {
	r.Requests += o.Requests
	r.Errors += o.Errors
	r.TotalUS += o.TotalUS
	r.MaxUS = max(r.MaxUS, o.MaxUS)
	for len(r.Hist) < len(o.Hist) {
		r.Hist = append(r.Hist, 0)
	}
	for i, n := range o.Hist {
		r.Hist[i] += n
	}
}

// Valid reports whether the numbers can belong together.
func (r Results) Valid() bool {
	var sum int64
	for _, n := range r.Hist {
		if n < 0 || n > r.Requests {
			return false
		}
		sum += n
	}
	return r.Requests > 0 && r.Errors >= 0 && r.Errors <= r.Requests && r.TotalUS >= 0 && r.MaxUS >= 0 &&
		r.MaxUS <= r.TotalUS && len(r.Hist) <= buckets && sum == r.Requests
}

// enough is how many requests must be slower than a percentile for it to mean something.
const enough = 10

// Quantile is the time within which a share q of the requests was answered. It
// is zero if there are too few requests to say.
func (r Results) Quantile(q float64) time.Duration {
	want := q * float64(r.Requests)
	if float64(r.Requests)*(1-q) < enough-1e-6 {
		return 0
	}
	var seen float64
	for i, n := range r.Hist {
		if n == 0 || seen+float64(n) < want {
			seen += float64(n)
			continue
		}
		part := (want - seen) / float64(n) // evenly spread within the bucket
		if i == 0 {
			return time.Duration(part * float64(Upper(0)))
		}
		at := float64(Upper(i-1)) * math.Exp2(part/perTwo)
		return min(time.Duration(at), time.Duration(r.MaxUS)*time.Microsecond)
	}
	return time.Duration(r.MaxUS) * time.Microsecond
}

// Figures are results for people.
type Figures struct {
	Requests   int64   `json:"requests"`
	Errors     int64   `json:"errors"`
	ErrorRatio float64 `json:"error_ratio"`
	// PerSecond is zero if it isn't known.
	PerSecond float64 `json:"per_second,omitempty"`
	// The times are zero if there were too few requests to say.
	Mean time.Duration `json:"mean_ns,omitempty"`
	P50  time.Duration `json:"p50_ns,omitempty"`
	P95  time.Duration `json:"p95_ns,omitempty"`
	P99  time.Duration `json:"p99_ns,omitempty"`
	Max  time.Duration `json:"max_ns,omitempty"`
}

// Figures sums the results up.
func (r Results) Figures(over time.Duration) Figures {
	f := Figures{Requests: r.Requests, Errors: r.Errors, P50: r.Quantile(.5), P95: r.Quantile(.95), P99: r.Quantile(.99),
		Max: time.Duration(r.MaxUS) * time.Microsecond}
	if r.Requests > 0 {
		f.ErrorRatio = float64(r.Errors) / float64(r.Requests)
		f.Mean = time.Duration(r.TotalUS/r.Requests) * time.Microsecond
		if over >= time.Second {
			f.PerSecond = float64(r.Requests) / over.Seconds()
		}
	}
	return f
}

// Change says how a time differs from an earlier one.
type Change string

// The changes. Less than a tenth is within what the measurement can't tell apart.
const (
	Unknown Change = ""
	Faster  Change = "faster"
	Slower  Change = "slower"
	Same    Change = "same"
)

// Compare judges two times, where zero means not known.
func Compare(before, after time.Duration) Change {
	switch {
	case before <= 0 || after <= 0:
		return Unknown
	case float64(after) < .9*float64(before):
		return Faster
	case float64(after) > float64(before)/.9:
		return Slower
	}
	return Same
}

// Row is what a proxy measured for one route on one service.
type Row struct {
	Stage Stage  `json:"stage"`
	Route string `json:"route"` // method and path, or empty for requests that match none
	New   bool   `json:"new"`
	Results
}

// Message is what a proxy sends every few seconds.
type Message struct {
	ProxyID string `json:"proxy_id"`
	Seq     int64  `json:"seq"`
	// Seconds is how long was measured, and Ago how long that is over.
	Seconds float64 `json:"seconds"`
	Ago     float64 `json:"ago"`
	Rows    []Row   `json:"rows"`
}
