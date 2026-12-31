package migration

import "math"

// Count is a number of requests and how many of them failed.
type Count struct {
	Requests int64 `json:"requests"`
	Errors   int64 `json:"errors"`
}

// Plus adds two counts.
func (c Count) Plus(o Count) Count { return Count{c.Requests + o.Requests, c.Errors + o.Errors} }

// Ratio is the share that failed, or zero without requests.
func (c Count) Ratio() float64 {
	if c.Requests == 0 {
		return 0
	}
	return float64(c.Errors) / float64(c.Requests)
}

// EvidenceLimit is the score at which the new service is judged to be worse. A
// service as good as the old one needs at least 5 million requests, on average,
// to reach it by bad luck: each of the two tests is wrong at most once in 10
// million. This holds for independent failures.
var EvidenceLimit = math.Log(1e7)

// Evidence adds up how strongly results say that the new service fails more
// often than expected. It is a pair of CUSUMs, running likelihood ratio tests:
// every failure raises the score, every good answer lowers it a little, and it
// never drops below zero, so a good past doesn't hide a new problem. One looks
// for a small worsening, the other for a large one, which it finds sooner.
type Evidence [2]Trail

// Trail is one score and what it is made of: the results since it was last zero.
type Trail struct {
	Score float64
	Run   Count
}

// Add takes in more results. The expected share of failures may change between
// calls. The increase is the smallest worsening that matters.
func (e *Evidence) Add(c Count, expected, increase float64) {
	expected = max(expected, increase/10)
	for i, by := range [2]float64{increase, 10 * increase} {
		worse := expected + by
		if worse >= 1 {
			continue // too close to failing always to tell the difference
		}
		t := &e[i]
		t.Score += float64(c.Errors)*math.Log(worse/expected) + float64(c.Requests-c.Errors)*math.Log((1-worse)/(1-expected))
		t.Run = t.Run.Plus(c)
		if t.Score <= 0 {
			*t = Trail{}
		}
	}
}

// Worst is the trail with the higher score.
func (e Evidence) Worst() Trail {
	if e[1].Score > e[0].Score {
		return e[1]
	}
	return e[0]
}

// Suspicious means that it is too early to move more traffic. Good results
// clear the suspicion again.
func (e *Evidence) Suspicious() bool { return e.Worst().Score > EvidenceLimit/2 }

// Strong reports whether the evidence is enough to go back.
func (e Evidence) Strong() bool { return e.Worst().Score > EvidenceLimit }

// ExpectedErrors is the share of failures that is normal for the old service. A
// few results can make a service look better than it is, so the share is rounded
// up to what they can't rule out, but by no more than half of the increase that
// matters.
func ExpectedErrors(old Count, increase float64) float64 {
	if old.Requests == 0 {
		return 0
	}
	e := float64(old.Errors)
	upper := (e + 1 + 2*math.Sqrt(e+1)) / float64(old.Requests)
	return min(upper, old.Ratio()+increase/2)
}
