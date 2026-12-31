package main

import (
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// rule is one check of class-validator, with the name that clients see.
type rule struct {
	name string
	ok   func(any) bool
	// breaks finds values for which the old check itself fails, which answers 500.
	breaks func(any) bool
}

type field struct {
	name     string
	optional bool // null and missing are fine
	each     int  // from this rule on, the rules are for the elements of a list
	rules    []rule
}

func optional(name string, rules ...rule) field {
	return field{name: name, optional: true, each: len(rules), rules: rules}
}

func required(name string, rules ...rule) field {
	return field{name: name, each: len(rules), rules: rules}
}

var (
	isString = rule{name: "isString", ok: func(v any) bool { _, ok := v.(string); return ok }}
	isInt    = rule{name: "isInt", ok: func(v any) bool { x, ok := v.(float64); return ok && x == math.Trunc(x) && !math.IsInf(x, 0) }}
	isArray  = rule{name: "isArray", ok: func(v any) bool { _, ok := v.([]any); return ok }}
	isPrice  = rule{name: "isNumber", ok: func(v any) bool {
		x, ok := v.(float64)
		if !ok || math.IsInf(x, 0) || math.IsNaN(x) {
			return false
		}
		_, decimals, _ := strings.Cut(numberText(x), ".")
		return x == math.Trunc(x) || len(decimals) <= 2
	}, breaks: func(v any) bool { // 1e-7 has no point, and the check looks for what follows it
		x, ok := v.(float64)
		return ok && x != math.Trunc(x) && !strings.Contains(numberText(x), ".")
	}}
	isDate = rule{name: "isDateString", ok: func(v any) bool { s, ok := v.(string); return ok && isISO(s) }}
)

func atLeast(n float64) rule {
	return rule{name: "min", ok: func(v any) bool { x, ok := v.(float64); return ok && x >= n }}
}

func atMost(n float64) rule {
	return rule{name: "max", ok: func(v any) bool { x, ok := v.(float64); return ok && x <= n }}
}

func length(name string, least, most int) rule {
	return rule{name: name, ok: func(v any) bool {
		s, ok := v.(string)
		n := textLength(s)
		return ok && n >= least && n <= most
	}}
}

func matches(r *regexp.Regexp) rule {
	return rule{name: "matches", ok: func(v any) bool { s, ok := v.(string); return ok && r.MatchString(s) }}
}

func fewItems(most int) rule {
	return rule{name: "arrayMaxSize", ok: func(v any) bool { l, ok := v.([]any); return ok && len(l) <= most }}
}

func oneOf(values ...any) rule {
	return rule{name: "isIn", ok: func(v any) bool {
		return slices.ContainsFunc(values, func(x any) bool { s, ok := v.(string); return ok && s == x })
	}}
}

// textLength counts characters. A variation selector after another character
// isn't counted.
func textLength(s string) (n int) {
	pair := false
	for _, r := range s {
		selector := r == '\uFE0E' || r == '\uFE0F'
		if selector && pair {
			pair = false
			continue
		}
		pair = !selector
		n++
	}
	return n
}

// ignored are the names that never reach an object of a class.
var ignored = []string{
	"__proto__", "constructor", "prototype", "hasOwnProperty", "isPrototypeOf", "propertyIsEnumerable", "toLocaleString",
	"toString", "valueOf", "__defineGetter__", "__defineSetter__", "__lookupGetter__", "__lookupSetter__",
}

// validate checks a body or query like NestJS's ValidationPipe and returns its fields.
func validate(v any, fields []field) (map[string]any, error) {
	in, list := map[string]any{}, false
	switch x := v.(type) {
	case *object:
		in = x.m
	case map[string]any:
		in = x
	case []any:
		list = true
		for i, e := range x {
			in[strconv.Itoa(i)] = e
		}
	}
	problems := map[string][]string{}
	for k := range in {
		if !slices.Contains(ignored, k) && !slices.ContainsFunc(fields, func(f field) bool { return f.name == k }) {
			problems[k] = []string{"whitelistValidation"}
		}
	}
	for _, f := range fields {
		v := in[f.name]
		if v == nil && f.optional {
			continue
		}
		for i, r := range f.rules {
			if r.breaks != nil && r.breaks(v) {
				return nil, errUnknownValue
			}
			ok := false
			if l, isList := v.([]any); isList && i >= f.each {
				ok = !slices.ContainsFunc(l, func(e any) bool { return !r.ok(e) })
			} else {
				ok = r.ok(v)
			}
			if !ok {
				problems[f.name] = append(problems[f.name], r.name)
			}
		}
		slices.Sort(problems[f.name])
	}
	for k, p := range problems {
		if len(p) == 0 {
			delete(problems, k)
		}
	}
	if len(problems) == 0 && list {
		problems["body"] = []string{"isObject"}
	}
	if len(problems) > 0 {
		return nil, failure{http.StatusUnprocessableEntity, map[string]any{"message": "Check the input", "problems": problems}}
	}
	return in, nil
}

const (
	space   = `[\s\v\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]`
	month   = `(?:0[1-9]|1[0-2])`
	day     = `(?:0[1-9]|[12]\d|3[01])`
	part    = `(?:[.,]\d+)?`
	compact = `(?:(?:(?:[01]\d|2[0-3])(?:[0-5]\d)?|24:?00)` + part + `)?(?:[0-5]\d` + part + `)?`
	colons  = `(?:[01]\d|2[0-3]):[0-5]\d(?:[.,]\d+|:[0-5]\d` + part + `)?`
	zone    = `(?:[zZ]|[+-](?:[01]\d|2[0-3]):?(?:[0-5]\d)?)?`
)

var (
	isoDate = regexp.MustCompile(`^[+-]?\d{4}(?:(?:-` + month + `(?:-` + day + `)?|` + month + `(?:` + day + `)?|-?W(?:[0-4]\d|5[0-3])(?:-?[1-7])?|-?(?:00[1-9]|0[1-9]\d|[12]\d{2}|3(?:[0-5]\d|6[1-6])))` +
		`(?:(?:T|` + space + `)(?:` + compact + `|` + colons + `)` + zone + `)?)?$`)
	yearAndMonth = regexp.MustCompile(`^[+-]?\d{6}(?:$|\W)`)
	ordinal      = regexp.MustCompile(`^(\d{4})-?(\d{3})(?:[ T]|$)`)
	numbers      = regexp.MustCompile(`(\d{4})-?(\d{0,2})-?(\d*)`)
)

// isISO is the strict ISO 8601 check of the validator package.
func isISO(s string) bool {
	if !isoDate.MatchString(s) || yearAndMonth.MatchString(s) {
		return false
	}
	if m := ordinal.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		return m[2] <= "365" || m[2] == "366" && y%4 == 0 && (y%100 != 0 || y%400 == 0)
	}
	m := numbers.FindStringSubmatch(s)
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	if mo == 0 || d == 0 {
		return true
	}
	return y > 99 && d < 100 && valid(y, mo, d) // JavaScript takes years below 100 for others
}

func valid(y, m, d int) bool {
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	return t.Year() == y && int(t.Month()) == m && t.Day() == d
}

var (
	fullDate = regexp.MustCompile(`^(\d{4})(?:-(\d\d)(?:-(\d\d))?)?$`)
	oddDate  = regexp.MustCompile(`^[+-]?(\d{4})-0?(\d\d)(?:(?:-|` + space + `)(\d\d?))?$`)
)

// day10 is new Date(text.slice(0, 10)) for texts that passed isISO: what is left
// of a longer form isn't always ISO, and V8 then guesses: a number that can be a
// day is the month, and a year of two digits is in this century or the last.
func day10(s string) (string, bool) {
	r := []rune(s)
	s = string(r[:min(len(r), 10)])
	m, guess := fullDate.FindStringSubmatch(s), false
	if m == nil {
		if m = oddDate.FindStringSubmatch(s); m == nil {
			if len(s) != 5 {
				return "", false
			}
			m = []string{"", s[1:], "", ""}
		}
		guess = true
	}
	n := []int{0, 1, 1}
	for i := range n {
		if m[i+1] != "" {
			n[i], _ = strconv.Atoi(m[i+1])
		}
	}
	if guess {
		if n[0] >= 1 && n[0] <= 31 {
			n[0], n[1], n[2] = n[2], n[0], n[1]
		}
		if n[0] < 50 {
			n[0] += 2000
		} else if n[0] < 100 {
			n[0] += 1900
		}
	}
	if n[1] < 1 || n[1] > 12 || n[2] < 1 || n[2] > 31 {
		return "", false
	}
	return time.Date(n[0], time.Month(n[1]), n[2], 0, 0, 0, 0, time.UTC).Format("2006-01-02"), true
}
