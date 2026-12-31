// Package compare decides whether two responses mean the same thing.
package compare

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Response is the part of a response that is compared.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Rules says what to look at.
type Rules struct {
	Headers      []string
	IgnoreFields []string
	// FormFields change by themselves, like a timestamp or a random ID. Their
	// values may differ, but not their type or format.
	FormFields []string
}

// Difference is one place where two values don't match. It never holds the
// values, which may be personal data.
type Difference struct {
	Path []string
	What string
}

func (d Difference) String() string {
	if len(d.Path) == 0 {
		return "body " + d.What
	}
	return strings.Join(d.Path, ".") + " " + d.What
}

// Diff returns a short description of the first differences, or "" for a match.
func Diff(a, b Response, r Rules) string {
	whole, ds := find(a, b, r)
	if whole != "" {
		return whole
	}
	out := make([]string, 0, 6)
	for i, d := range ds {
		if i == 5 {
			out = append(out, "and more")
			break
		}
		out = append(out, d.String())
	}
	return strings.Join(out, ", ")
}

// fieldName is a key that a programmer chose. Others may be data, such as an
// email address or an ID, and are never repeated.
var (
	fieldName  = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$-]{0,39}$`)
	manyDigits = regexp.MustCompile(`\d{4}`)
)

// maxKinds limits how many problems of one answer are told apart.
const maxKinds = 5

// Kinds describes the differences so that the same problem in many answers
// gives the same text. List positions and keys that may be data become "*", as
// in the paths of Rules.
func Kinds(a, b Response, r Rules) (out []string) {
	whole, ds := find(a, b, r)
	if whole != "" {
		return []string{whole}
	}
	for _, d := range ds {
		path := make([]string, len(d.Path))
		for i, k := range d.Path {
			if path[i] = k; !fieldName.MatchString(k) || manyDigits.MatchString(k) {
				path[i] = "*"
			}
		}
		if kind := (Difference{path, d.What}).String(); !slices.Contains(out, kind) {
			if out = append(out, kind); len(out) == maxKinds {
				break
			}
		}
	}
	return out
}

// find returns either one difference of the whole answer, or those in the body.
func find(a, b Response, r Rules) (whole string, ds []Difference) {
	if a.Status != b.Status {
		return fmt.Sprintf("status %d became %d", a.Status, b.Status), nil
	}
	for _, h := range r.Headers {
		if strings.Join(a.Header.Values(h), ",") != strings.Join(b.Header.Values(h), ",") {
			return "header " + http.CanonicalHeaderKey(h) + " differs", nil
		}
	}
	if bytes.Equal(a.Body, b.Body) {
		return "", nil
	}
	va, errA := Parse(a.Body)
	vb, errB := Parse(b.Body)
	if errA != nil || errB != nil {
		return "body differs", nil
	}
	split := func(fields []string) (out [][]string) {
		for _, f := range fields {
			out = append(out, strings.Split(f, "."))
		}
		return out
	}
	return "", Values(va, vb, Fields{Ignore: split(r.IgnoreFields), Form: split(r.FormFields)})
}

// Parse keeps numbers as written, so 0.1 and large IDs are compared exactly.
func Parse(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("extra data")
	}
	return v, nil
}

// Fields lists the paths with special treatment. "*" stands for any one step.
type Fields struct {
	Ignore, Form [][]string
	// Later is how much later b was made than a. Times that change by
	// themselves must be about this far apart, which catches a wrong time zone.
	Later time.Duration
}

// maxDifferences limits the work on two entirely different documents.
const maxDifferences = 1000

// Values compares two parsed JSON values.
func Values(a, b any, f Fields) []Difference {
	w := walker{Fields: f}
	w.walk(a, b, nil, false)
	return w.out
}

type walker struct {
	Fields
	out []Difference
}

func matches(path []string, rules [][]string) bool {
	return slices.ContainsFunc(rules, func(r []string) bool {
		return slices.EqualFunc(r, path, func(want, got string) bool { return want == "*" || want == got })
	})
}

func (w *walker) add(path []string, what string) {
	w.out = append(w.out, Difference{Path: path, What: what})
}

func (w *walker) walk(a, b any, path []string, form bool) {
	if len(w.out) >= maxDifferences || matches(path, w.Ignore) {
		return
	}
	form = form || matches(path, w.Form)
	at := func(k string) []string { return append(path[:len(path):len(path)], k) }
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			w.add(path, "has another type")
			return
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		for k := range y {
			if _, both := x[k]; !both {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			va, inA := x[k]
			vb, inB := y[k]
			switch {
			case inA && inB:
				w.walk(va, vb, at(k), form)
			case matches(at(k), w.Ignore):
			case inA:
				w.add(at(k), "is missing")
			default:
				w.add(at(k), "is new")
			}
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			w.add(path, "has another length or type")
			return
		}
		for i := range x {
			w.walk(x[i], y[i], at(strconv.Itoa(i)), form)
		}
	default:
		if a == b {
			return
		}
		if !form {
			w.add(path, "differs")
			return
		}
		fa, fb := formOf(a), formOf(b)
		if fa != fb {
			w.add(path, "has another format: "+fa+" became "+fb)
			return
		}
		ta, okA := Time(a)
		tb, okB := Time(b)
		if okA && okB {
			if off := tb.Sub(ta) - w.Later; off > clockSlack || off < -clockSlack {
				w.add(path, "is a time that is off by more than "+clockSlack.String())
			}
		}
	}
}

// clockSlack is less than the smallest step between time zones.
const clockSlack = 10 * time.Minute

var (
	digits    = regexp.MustCompile(`\d`)
	timeLike  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}([T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?( ?(Z|[+-]\d{2}(:?\d{2})?))?)?$`)
	uuidLike  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-([0-9a-f])[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	hexLike   = regexp.MustCompile(`^[0-9a-f]{8,}$`)
	upperHex  = regexp.MustCompile(`^[0-9A-F]{8,}$`)
	tokenLike = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	allDigits = regexp.MustCompile(`^\d+$`)
)

// formOf describes the type and format of a value, without the value.
func formOf(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "true or false"
	case json.Number:
		s := strings.TrimPrefix(x.String(), "-")
		switch {
		case !allDigits.MatchString(s):
			return "a number with a fraction"
		case len(s) >= 10: // seconds, milliseconds or microseconds since 1970
			return fmt.Sprintf("a whole number of %d digits", len(s))
		}
		return "a whole number"
	case string:
		if timeLike.MatchString(x) {
			return "a time like " + digits.ReplaceAllString(x, "0")
		}
		if _, err := http.ParseTime(x); err == nil {
			return "an HTTP date"
		}
		if m := uuidLike.FindStringSubmatch(x); m != nil {
			return "a version " + m[1] + " UUID"
		}
		kind := "a text"
		switch {
		case allDigits.MatchString(x):
			kind = "digits"
		case hexLike.MatchString(x):
			kind = "lower-case hexadecimal"
		case upperHex.MatchString(x):
			kind = "upper-case hexadecimal"
		case tokenLike.MatchString(x):
			kind = "letters and digits"
		}
		return fmt.Sprintf("%s of length %d", kind, len(x))
	}
	return "an object or a list"
}

// Time reads a value as a moment, if it is written like one.
func Time(v any) (time.Time, bool) {
	switch x := v.(type) {
	case string:
		for _, l := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07"} {
			if t, err := time.Parse(l, x); err == nil {
				return t, true
			}
		}
		if t, err := http.ParseTime(x); err == nil {
			return t, true
		}
	case json.Number:
		n, err := x.Int64()
		if s := x.String(); err == nil && len(s) == 13 {
			return time.UnixMilli(n), true
		} else if err == nil && len(s) == 10 {
			return time.Unix(n, 0), true
		}
	}
	return time.Time{}, false
}
