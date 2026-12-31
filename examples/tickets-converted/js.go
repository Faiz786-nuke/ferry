package main

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// object is a JSON object that remembers the order of its keys.
type object struct {
	keys []string
	m    map[string]any
}

func (o *object) set(k string, v any) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

func (o *object) remove(k string) {
	delete(o.m, k)
	o.keys = slices.DeleteFunc(o.keys, func(x string) bool { return x == k })
}

// decodeUTF8 reads text like Node.js: each byte that doesn't fit becomes U+FFFD,
// but the start of a character that was cut off counts once.
func decodeUTF8(b []byte) string {
	var s strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		for r == utf8.RuneError && n < len(b) && !utf8.FullRune(b[:n+1]) {
			n++
		}
		s.WriteRune(r)
		b = b[n:]
	}
	return s.String()
}

// parseJSON reads JSON. Clients see one message for every mistake in it.
func parseJSON(text string) (any, bool) {
	if !json.Valid([]byte(text)) {
		return nil, false
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	return jsonValue(d), true
}

func jsonValue(d *json.Decoder) any {
	t, _ := d.Token()
	switch x := t.(type) {
	case json.Number:
		f, _ := x.Float64() // too large becomes Infinity
		return f
	case json.Delim:
		if x == '[' {
			list := []any{}
			for d.More() {
				list = append(list, jsonValue(d))
			}
			_, _ = d.Token()
			return list
		}
		o := &object{m: map[string]any{}}
		for d.More() {
			k, _ := d.Token()
			o.set(k.(string), jsonValue(d))
		}
		_, _ = d.Token()
		return o
	}
	return t
}

// units counts characters like JavaScript does.
func units(s string) (n int) {
	for _, r := range s {
		if n++; r > 0xFFFF {
			n++
		}
	}
	return n
}

// numberText writes a number like JavaScript does.
func numberText(x float64) string {
	switch {
	case x == 0:
		return "0"
	case math.IsInf(x, 0):
		return map[bool]string{true: "Infinity", false: "-Infinity"}[x > 0]
	case math.IsNaN(x):
		return "NaN"
	case math.Abs(x) >= 1e21 || math.Abs(x) < 1e-6:
		s := strconv.FormatFloat(x, 'e', -1, 64)
		return strings.Replace(strings.Replace(s, "e-0", "e-", 1), "e+0", "e+", 1)
	}
	return strconv.FormatFloat(x, 'f', -1, 64)
}

// textNumber is Number(s).
func textNumber(s string) float64 {
	s = strings.TrimFunc(s, func(r rune) bool {
		return strings.ContainsRune("\t\n\v\f\r \u00a0\u1680\u2028\u2029\u202f\u205f\u3000\ufeff", r) || r >= 0x2000 && r <= 0x200a
	})
	switch {
	case s == "":
		return 0
	case s == "Infinity" || s == "+Infinity":
		return math.Inf(1)
	case s == "-Infinity":
		return math.Inf(-1)
	case len(s) > 2 && s[0] == '0' && strings.IndexByte("xXoObB", s[1]) >= 0:
		base := map[byte]float64{'x': 16, 'o': 8, 'b': 2}[s[1]|0x20]
		f := 0.0
		for _, c := range []byte(strings.ToLower(s[2:])) {
			d := float64(strings.IndexByte("0123456789abcdef", c))
			if d < 0 || d >= base {
				return math.NaN()
			}
			f = float64(f*base) + d
		}
		return f
	}
	if strings.Trim(s, "0123456789.eE+-") != "" {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(s, 64)
	if errors.Is(err, strconv.ErrSyntax) {
		return math.NaN()
	}
	return f
}
