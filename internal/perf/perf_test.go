package perf

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func TestQuantilesAreClose(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	var r, a, b Results
	var all []time.Duration
	for i := range 50_000 {
		d := time.Duration(math.Exp(rng.NormFloat64()*1.2+1.5) * float64(time.Millisecond))
		all = append(all, d)
		r.Add(i%100 != 0, d)
		if i%2 == 0 {
			a.Add(i%100 != 0, d)
		} else {
			b.Add(i%100 != 0, d)
		}
	}
	slices.Sort(all)
	for _, q := range []float64{.01, .5, .95, .99, .999} {
		want, got := all[int(q*float64(len(all)))], r.Quantile(q)
		if off := math.Abs(float64(got)/float64(want) - 1); off > .05 {
			t.Errorf("%g: %s instead of %s", q, got, want)
		}
	}
	a.Merge(b)
	if !a.Valid() || !r.Valid() || a.Requests != r.Requests || a.Errors != 500 || a.MaxUS != r.MaxUS || a.TotalUS != r.TotalUS || a.Quantile(.95) != r.Quantile(.95) {
		t.Error("two halves don't make a whole")
	}
	f := r.Figures(100 * time.Second)
	if f.PerSecond != 500 || f.ErrorRatio != .01 || f.Max < f.P99 || f.P99 < f.P95 || f.P95 < f.Mean || f.Mean < f.P50 {
		t.Errorf("%+v", f)
	}
}

func TestTooFewRequestsSayNothing(t *testing.T) {
	var r Results
	for range 199 {
		r.Add(true, 3*time.Millisecond)
	}
	if f := r.Figures(0); f.P50 == 0 || f.P95 != 0 || f.P99 != 0 || f.PerSecond != 0 {
		t.Errorf("199 requests: %+v", f)
	}
	r.Add(true, 3*time.Millisecond)
	if f := r.Figures(0); f.P95 < 2800*time.Microsecond || f.P95 > 3*time.Millisecond || f.P99 != 0 {
		t.Errorf("200 requests: %+v", f)
	}
	if (Results{}).Figures(time.Hour) != (Figures{}) {
		t.Error("nothing isn't nothing")
	}
}

func TestExtremesFit(t *testing.T) {
	var r Results
	for _, d := range []time.Duration{-1, 0, 1, 50 * time.Microsecond, time.Minute, 10 * time.Hour} {
		r.Add(false, d)
	}
	if !r.Valid() || len(r.Hist) != buckets || Upper(buckets-1) < time.Minute {
		t.Errorf("%+v", r)
	}
	for i := range buckets - 1 {
		if got := bucket(float64(Upper(i)) / float64(time.Microsecond) * .999); got != i {
			t.Errorf("just under the end of bucket %d is in %d", i, got)
		}
	}
	for _, bad := range []Results{{}, {Requests: 1}, {Requests: 1, Errors: 2, Hist: []int64{1}}, {Requests: 1, Hist: []int64{2, -1}}, {Requests: 1, MaxUS: 5, Hist: []int64{1}}} {
		if bad.Valid() {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestCompare(t *testing.T) {
	for want, d := range map[Change][2]time.Duration{Faster: {100, 80}, Slower: {80, 100}, Same: {100, 95}, Unknown: {0, 5}} {
		if got := Compare(d[0], d[1]); got != want {
			t.Errorf("%v: %q", d, got)
		}
	}
}
