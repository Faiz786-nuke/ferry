package main

import (
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// rule returns what is wrong with a value, or "".
type rule func(v any) string

type field struct {
	name     string
	rule     rule
	required bool
	nullable bool
}

func isText(least, most int) rule {
	return func(v any) string {
		s, ok := v.(string)
		switch {
		case !ok:
			return "must be a text"
		case units(strings.TrimFunc(s, isSpace)) < least:
			return fmt.Sprintf("needs at least %d characters", least)
		case units(s) > most:
			return fmt.Sprintf("can have at most %d characters", most)
		}
		return ""
	}
}

var emailRe = func() *regexp.Regexp {
	const c = `[^\t-\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}@]+`
	return regexp.MustCompile("^" + c + "@" + c + `\.` + c + "$")
}()

func isEmail(v any) string {
	if s, ok := v.(string); ok && units(s) <= 254 && emailRe.MatchString(s) {
		return ""
	}
	return "must be an email address"
}

func isWhole(least, most int) rule {
	return func(v any) string {
		if n, ok := v.(float64); ok && n == math.Trunc(n) && n >= float64(least) && n <= float64(most) {
			return ""
		}
		return fmt.Sprintf("must be a whole number from %d to %d", least, most)
	}
}

func isMoney(v any) string {
	if n, ok := v.(float64); ok && n >= 0 && n < 1e8 {
		c := float64(n * 100)
		if math.Abs(c-round(c)) < 1e-6 {
			return ""
		}
	}
	return "must be an amount with two decimals"
}

var tagRe = regexp.MustCompile(`^[a-z0-9-]{1,20}$`)

func isTags(v any) string {
	l, ok := v.([]any)
	if ok && len(l) <= 10 && !slices.ContainsFunc(l, func(e any) bool { s, ok := e.(string); return !ok || !tagRe.MatchString(s) }) {
		return ""
	}
	return "must be a list of up to 10 short words"
}

// check returns the known fields. null counts as missing, unless the field is
// nullable.
func check(body any, want ...field) (map[string]any, error) {
	in, ok := body.(map[string]any)
	if !ok {
		return nil, problem{status: http.StatusBadRequest, message: "send a JSON object"}
	}
	out := map[string]any{}
	var bad fields
	for _, f := range want {
		v, there := in[f.name]
		text := ""
		switch {
		case there && v == nil && f.nullable:
			out[f.name] = nil
			continue
		case v == nil && !f.required:
			continue
		case v == nil:
			text = "is required"
		default:
			text = f.rule(v)
		}
		if text != "" {
			bad = append(bad, struct{ name, text string }{f.name, text})
		} else {
			out[f.name] = v
		}
	}
	if len(bad) > 0 {
		return nil, problem{http.StatusUnprocessableEntity, "invalid fields", bad}
	}
	return out, nil
}

var idRe = regexp.MustCompile(`^[1-9]\d{0,17}$`)

func checkID(s string) error {
	if !idRe.MatchString(s) {
		return errNotFound
	}
	return nil
}
