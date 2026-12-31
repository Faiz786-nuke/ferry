package main

import (
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// This file reads queries and forms like the qs package, version 6.16, with the
// settings of Express 5 for forms: a=1&a=2, a[]=1, a[2]=x, a[b][c]=1. One thing is
// simpler: a list index at or over the limit makes an object, but adding more
// values to such an object isn't repeated in every detail.

type qsOptions struct {
	depth, arrayLimit int
	strictDepth       bool
}

// list can have holes, like an array in JavaScript.
type list struct {
	at       map[int]any
	length   int
	conflict int // the last index that was added because of a conflict, or -1
}

type tree struct {
	keys     []string
	at       map[string]any
	conflict int
}

func newList(v ...any) *list {
	l := &list{at: map[int]any{}, conflict: -1}
	for _, x := range v {
		l.set(l.length, x)
	}
	return l
}

func newTree() *tree { return &tree{at: map[string]any{}, conflict: -1} }

func (l *list) set(i int, v any) {
	l.at[i] = v
	l.length = max(l.length, i+1)
}

func (l *list) indexes() []int {
	out := make([]int, 0, len(l.at))
	for i := range l.at {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

func (o *tree) set(k string, v any) {
	if _, ok := o.at[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.at[k] = v
}

// concat is [].concat(...v).
func concat(v ...any) *list {
	out := newList()
	for _, x := range v {
		l, ok := x.(*list)
		if !ok {
			out.set(out.length, x)
			continue
		}
		from := out.length
		for i, e := range l.at {
			out.at[from+i] = e
		}
		out.length = from + l.length
	}
	return out
}

var errDepth = errors.New("the query is too deep")

func parseQuery(s string, o qsOptions) (map[string]any, error) {
	raw := strings.Split(s, "&")
	clean := strings.NewReplacer("%5B", "[", "%5b", "[", "%5D", "]", "%5d", "]")
	pairs := newTree()
	for _, r := range raw[:min(len(raw), 1000)] {
		part := clean.Replace(r)
		pos := strings.Index(part, "=")
		if b := strings.Index(part, "]="); b >= 0 && b+1 != pos && (strings.Contains(part[:pos], "[") || strings.Contains(r, "]=")) {
			pos = b + 1
		}
		key, value := part, ""
		if pos >= 0 {
			key, value = part[:pos], decode(part[pos+1:])
		}
		key = decode(key)
		if old, ok := pairs.at[key].(*list); ok {
			old.set(old.length, value) // no copy: there can be 1000 of them
		} else if old, ok := pairs.at[key]; ok {
			pairs.set(key, newList(old, value))
		} else {
			pairs.set(key, value)
		}
	}
	out := newTree()
	for _, k := range pairs.keys {
		segments, err := split(k, o)
		if err != nil {
			return nil, err
		}
		if len(segments) > 0 {
			out, _ = merge(out, nest(segments, pairs.at[k], o)).(*tree)
		}
	}
	m, _ := values(out).(map[string]any)
	return m, nil
}

func decode(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	if d, err := url.PathUnescape(s); err == nil && utf8.ValidString(d) {
		return d
	}
	return s
}

// split turns a[b][c] into a, [b] and [c].
func split(key string, o qsOptions) (out []string, err error) {
	open := strings.Index(key, "[")
	if open < 0 {
		if key == "" {
			return nil, nil
		}
		return []string{key}, nil
	}
	if open > 0 {
		out = append(out, key[:open])
	}
	for n := 0; open >= 0 && n < o.depth; n++ {
		level, end := 0, -1
		for i := open; i < len(key) && end < 0; i++ {
			switch key[i] {
			case '[':
				level++
			case ']':
				if level--; level == 0 {
					end = i
				}
			}
		}
		if end < 0 {
			return append(out, "["+key[open:]+"]"), nil
		}
		out = append(out, key[open:end+1])
		next := strings.Index(key[end+1:], "[")
		if next < 0 {
			return out, nil
		}
		open = end + 1 + next
	}
	if o.strictDepth {
		return nil, errDepth
	}
	return append(out, "["+key[open:]+"]"), nil
}

func nest(segments []string, leaf any, o qsOptions) any {
	for _, s := range slices.Backward(segments) {
		if s == "[]" {
			leaf = concat(leaf)
			continue
		}
		name := s
		if s[0] == '[' && s[len(s)-1] == ']' {
			name = s[1 : len(s)-1]
		}
		if i, err := strconv.Atoi(name); err == nil && i >= 0 && strconv.Itoa(i) == name && name != s && i < o.arrayLimit {
			l := newList()
			l.set(i, leaf)
			leaf = l
			continue
		}
		obj := newTree()
		if name != "__proto__" {
			obj.set(name, leaf)
		}
		leaf = obj
	}
	return leaf
}

func container(v any) bool {
	_, isText := v.(string)
	return !isText
}

// merge puts source into target and returns the result.
func merge(target, source any) any {
	if !container(source) {
		switch t := target.(type) {
		case *list:
			t.set(t.length, source)
			return t
		case *tree:
			if t.conflict >= 0 {
				t.conflict++
				t.set(strconv.Itoa(t.conflict), source)
				return t
			}
			l := newList(t, source)
			l.conflict = 1
			return l
		}
		return newList(target, source)
	}
	if !container(target) {
		out := concat(target, source)
		if _, ok := source.(*tree); ok {
			out.conflict = out.length - 1
		}
		return out
	}
	from, listToList := source.(*list)
	into, ok := target.(*list)
	if ok && listToList {
		for _, i := range from.indexes() {
			old, taken := into.at[i]
			switch {
			case !taken:
				into.set(i, from.at[i])
			case container(old) && container(from.at[i]):
				into.set(i, merge(old, from.at[i]))
			default:
				into.set(into.length, from.at[i])
			}
		}
		return into
	}
	out, _ := target.(*tree)
	if ok {
		out = newTree()
		for _, i := range into.indexes() {
			out.set(strconv.Itoa(i), into.at[i])
		}
		if into.conflict >= 0 {
			out.conflict = into.length - 1
		}
	}
	add := func(k string, v any) {
		if old, ok := out.at[k]; ok {
			v = merge(old, v)
		}
		out.set(k, v)
		if n, err := strconv.Atoi(k); err == nil && out.conflict >= 0 && strconv.Itoa(n) == k {
			out.conflict = max(out.conflict, n)
		}
	}
	if listToList {
		for _, i := range from.indexes() {
			add(strconv.Itoa(i), from.at[i])
		}
	} else if s, ok := source.(*tree); ok {
		for _, k := range s.keys {
			add(k, s.at[k])
		}
	}
	return out
}

// plain removes the holes and gives the usual Go types.
func values(v any) any {
	switch x := v.(type) {
	case *list:
		out := make([]any, 0, len(x.at))
		for _, i := range x.indexes() {
			out = append(out, values(x.at[i]))
		}
		return out
	case *tree:
		out := map[string]any{}
		for k, e := range x.at {
			out[k] = values(e)
		}
		return out
	}
	return v
}
