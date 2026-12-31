package main

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// request is one call after routing, checked and converted by the schemas.
type request struct {
	*http.Request
	w      http.ResponseWriter
	person person
	id     string // the parameter in the path
	params *object
	query  *object
	body   any
}

// number returns a whole number as text, because the old service sends its
// numbers to the database as text, and large ones look like 1e+21 there.
func number(v any) string { return numberText(v.(float64)) }

// problem is an answer that a handler decides on.
type problem struct {
	status int
	title  string
	extra  map[string]any
}

func (p problem) Error() string { return p.title }

// failure is an error of the framework.
type failure struct {
	status  int
	message string
}

func (f failure) Error() string { return f.message }

const contentType = "application/json; charset=utf-8"

const word = "[\\w!#$%&'*+.^`|~-]+"

var (
	mediaType = regexp.MustCompile(`^\s*(` + word + `/` + word + `)\s*(?:;(?:[ \t]*(?:` + word + `=(?:"(?:[^"\\]|\\.)*"|` + word + `)[ \t]*)?(?:;|$))*)?$`)
)

var errUnknownType = failure{http.StatusUnsupportedMediaType, "Unsupported Media Type"}

// readBody follows Fastify's rules for when there is a body and who reads it. If
// no route fits, a body of an unknown type doesn't matter, but a broken one does.
func readBody(r *http.Request, most int64, noRoute bool) (any, error) {
	kind, typed := r.Header.Get("Content-Type"), len(r.Header.Values("Content-Type")) > 0
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, "QUERY":
	default:
		return nil, nil
	}
	if !typed && r.Method == "QUERY" {
		return nil, failure{http.StatusBadRequest, "Method 'QUERY' must provide a 'Content-Type' header."}
	}
	if !typed && r.ContentLength == 0 {
		return nil, nil
	}
	m := mediaType.FindStringSubmatch(kind)
	if typed && m == nil {
		return nil, errUnknownType
	}
	name := ""
	if m != nil {
		name = strings.ToLower(m[1])
	}
	if name != "application/json" && name != "text/plain" {
		if noRoute {
			return nil, nil
		}
		return nil, errUnknownType
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, most+1))
	switch {
	case int64(len(b)) > most:
		return nil, failure{http.StatusRequestEntityTooLarge, "Request body is too large"}
	case err != nil:
		return nil, failure{http.StatusBadRequest, "aborted"}
	case name == "text/plain":
		return decodeUTF8(b), nil
	case len(b) == 0:
		return nil, failure{http.StatusBadRequest, "Body cannot be empty when content-type is set to 'application/json'"}
	}
	text := strings.TrimPrefix(decodeUTF8(b), "\ufeff")
	v, ok := parseJSON(text)
	if !ok || poisoned(v) {
		return nil, failure{http.StatusBadRequest, "Body is not valid JSON but content-type is set to 'application/json'"}
	}
	return v, nil
}

// poisoned finds keys that could change every object of a JavaScript program.
func poisoned(v any) bool {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if poisoned(e) {
				return true
			}
		}
	case *object:
		for k, e := range x.m {
			if c, ok := e.(*object); k == "__proto__" || k == "constructor" && ok && slices.Contains(c.keys, "prototype") || poisoned(e) {
				return true
			}
		}
	}
	return false
}

// readQuery splits a query. A name that comes twice becomes a list.
func readQuery(raw string) *object {
	o := &object{m: map[string]any{}}
	for pair := range strings.SplitSeq(raw, "&") {
		k, v, both := strings.Cut(pair, "=")
		if !both && k == "" {
			continue
		}
		k, v = unescape(k), unescape(v)
		switch old := o.m[k].(type) {
		case nil:
			o.set(k, v)
		case []any:
			o.m[k] = append(old, v)
		default:
			o.m[k] = []any{old, v}
		}
	}
	return o
}

func unescape(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	if u, err := url.PathUnescape(s); err == nil && utf8.ValidString(u) && u != "" {
		return u
	}
	return s
}

// fromLatin1 reads a header or address like Node.js does: each byte is a character.
func fromLatin1(s string) string {
	r := make([]rune, len(s))
	for i := range len(s) {
		r[i] = rune(s[i])
	}
	return string(r)
}

// badAddress reports escapes that aren't valid. Fastify refuses them first.
func badAddress(path string) bool {
	s, err := url.PathUnescape(path)
	return err != nil || !utf8.ValidString(s)
}

// plain decodes a path, but not characters that would change its parts.
func plain(path string) string {
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		if path[i] == '%' { // the escapes are valid, or the service has answered already
			if c, _ := url.PathUnescape(path[i : i+3]); !strings.Contains("%#$&+,/:;=?@", c) {
				b.WriteString(c)
				i += 2
				continue
			}
		}
		b.WriteByte(path[i])
	}
	return b.String()
}

var errNotFound = errors.New("no route")

// ascii says whether an address has only the bytes that Node.js accepts.
func ascii(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > 0x7f })
}

// hangUp is Fastify's answer to a request that Node.js can't read.
func hangUp(w http.ResponseWriter) {
	w.Header().Set("Connection", "close")
	sendJSON(w, http.StatusBadRequest, "application/json", map[string]any{"error": "Bad Request", "message": "Client Error", "statusCode": 400})
}
