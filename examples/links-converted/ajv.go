package main

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// schema is the part of JSON Schema that the routes use. Fastify's validator
// (Ajv) changes the input while it checks: it turns texts into numbers, wraps
// and unwraps lists, adds defaults and removes unknown fields.
type schema struct {
	types    []string
	min, max *float64
	below    *float64 // exclusiveMaximum
	shortest int
	longest  *int // characters or items
	pattern  *regexp.Regexp
	date     bool
	enum     []string
	unique   bool
	items    *schema
	fields   []field
	required []string
	fewest   int  // fields
	strip    bool // remove unknown fields
	fallback any
}

type field struct {
	name string
	*schema
}

func limit[T any](x T) *T { return &x }

// invalid is the first rule that the input breaks.
type invalid struct{ path, keyword, message string }

func (s *schema) check(v *any, path string) *invalid {
	if !s.coerce(v) {
		return &invalid{path, "type", "must be " + strings.Join(s.types, ",")}
	}
	switch x := (*v).(type) {
	case float64:
		if math.IsInf(x, 0) {
			break // the rules for numbers are only for finite ones
		}
		return s.number(x, path)
	case string:
		return s.text(x, path)
	case []any:
		return s.list(x, path)
	case *object:
		return s.object(x, path)
	}
	return s.oneOf(*v, path)
}

func is(t string, v any) bool {
	switch x := v.(type) {
	case nil:
		return t == "null"
	case bool:
		return t == "boolean"
	case string:
		return t == "string"
	case float64:
		return t == "number" && !math.IsInf(x, 0) || t == "integer" && x == math.Trunc(x) && !math.IsInf(x, 0)
	case []any:
		return t == "array"
	case *object:
		return t == "object"
	}
	return false
}

func (s *schema) fits(v any) bool {
	return slices.ContainsFunc(s.types, func(t string) bool { return is(t, v) })
}

// coerce makes the value fit one of the types, if a rule allows it.
func (s *schema) coerce(v *any) bool {
	if s.fits(*v) {
		return true
	}
	if slices.Equal(s.types, []string{"object"}) {
		return false
	}
	if l, ok := (*v).([]any); ok && len(l) == 1 {
		if *v = l[0]; s.fits(*v) {
			return true
		}
	}
	for _, t := range s.types {
		if x, ok := turn(t, *v); ok {
			*v = x
			return true
		}
	}
	return false
}

func turn(t string, v any) (any, bool) {
	switch v.(type) {
	case []any, *object:
		return nil, false
	}
	switch t {
	case "string":
		switch x := v.(type) {
		case nil:
			return "", true
		case bool:
			return strconv.FormatBool(x), true
		case float64:
			return numberText(x), true
		}
	case "number", "integer":
		var f float64
		switch x := v.(type) {
		case nil:
		case bool:
			if x {
				f = 1
			}
		case string:
			if f = textNumber(x); x == "" || math.IsNaN(f) {
				return nil, false
			}
		default:
			return nil, false
		}
		return f, t == "number" || math.IsInf(f, 0) || f == math.Trunc(f)
	case "boolean":
		switch v {
		case "false", 0.0, nil:
			return false, true
		case "true", 1.0:
			return true, true
		}
	case "null":
		return nil, v == "" || v == 0.0 || v == false
	case "array":
		return []any{v}, true
	}
	return nil, false
}

func (s *schema) oneOf(v any, path string) *invalid {
	if x, ok := v.(string); len(s.enum) > 0 && (!ok || !slices.Contains(s.enum, x)) {
		return &invalid{path, "enum", "must be equal to one of the allowed values"}
	}
	return nil
}

func (s *schema) number(x float64, path string) *invalid {
	switch {
	case s.max != nil && x > *s.max:
		return &invalid{path, "maximum", "must be <= " + numberText(*s.max)}
	case s.min != nil && x < *s.min:
		return &invalid{path, "minimum", "must be >= " + numberText(*s.min)}
	case s.below != nil && x >= *s.below:
		return &invalid{path, "exclusiveMaximum", "must be < " + numberText(*s.below)}
	}
	return s.oneOf(x, path)
}

func (s *schema) text(x, path string) *invalid {
	n := utf8.RuneCountInString(x)
	switch {
	case s.longest != nil && n > *s.longest:
		return &invalid{path, "maxLength", fmt.Sprintf("must NOT have more than %d characters", *s.longest)}
	case n < s.shortest:
		return &invalid{path, "minLength", fmt.Sprintf("must NOT have fewer than %d characters", s.shortest)}
	case s.pattern != nil && !s.pattern.MatchString(x):
		return &invalid{path, "pattern", fmt.Sprintf(`must match pattern "%s"`, s.pattern)}
	case s.date && !isDate(x):
		return &invalid{path, "format", `must match format "date"`}
	}
	return s.oneOf(x, path)
}

func isDate(x string) bool {
	_, err := time.Parse("2006-01-02", x)
	return err == nil
}

func (s *schema) list(l []any, path string) *invalid {
	if s.longest != nil && len(l) > *s.longest {
		return &invalid{path, "maxItems", fmt.Sprintf("must NOT have more than %d items", *s.longest)}
	}
	for i := range l {
		if bad := s.items.check(&l[i], path+"/"+strconv.Itoa(i)); bad != nil {
			return bad
		}
	}
	if s.unique {
		for i := len(l) - 1; i > 0; i-- {
			for j := i - 1; j >= 0; j-- {
				if l[i] == l[j] {
					return &invalid{path, "uniqueItems", fmt.Sprintf("must NOT have duplicate items (items ## %d and %d are identical)", i, j)}
				}
			}
		}
	}
	return nil
}

func (s *schema) object(o *object, path string) *invalid {
	for _, f := range s.fields {
		if _, ok := o.m[f.name]; !ok && f.fallback != nil {
			o.set(f.name, f.fallback)
		}
	}
	if len(o.keys) < s.fewest {
		return &invalid{path, "minProperties", fmt.Sprintf("must NOT have fewer than %d properties", s.fewest)}
	}
	for _, name := range s.required {
		if _, ok := o.m[name]; !ok {
			return &invalid{path, "required", fmt.Sprintf("must have required property '%s'", name)}
		}
	}
	if s.strip {
		for _, k := range slices.Clone(o.keys) {
			if !slices.ContainsFunc(s.fields, func(f field) bool { return f.name == k }) {
				o.remove(k)
			}
		}
	}
	for _, f := range s.fields {
		if v, ok := o.m[f.name]; ok {
			bad := f.check(&v, path+"/"+f.name)
			if o.m[f.name] = v; bad != nil {
				return bad
			}
		}
	}
	return nil
}
