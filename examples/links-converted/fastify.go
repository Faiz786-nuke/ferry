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
	id     string // the parameter in the path
	params *object
	query  *object
	body   any
}

// failure is an error with the fields that Fastify's own answers have.
type failure struct {
	status  int
	code    string
	message string
}

func (f failure) Error() string { return f.message }

func (f failure) send(w http.ResponseWriter) {
	if f.code == "ERR_INVALID_CHAR" { // Fastify sends this error without a type
		o := &object{m: map[string]any{}}
		o.set("statusCode", float64(f.status))
		o.set("code", f.code)
		o.set("error", statusText(f.status))
		o.set("message", f.message)
		w.Header()["Content-Type"] = nil
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, stringify(o))
		return
	}
	sendJSON(w, f.status, contentType, struct {
		Status  int    `json:"statusCode"`
		Code    string `json:"code,omitempty"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}{f.status, f.code, statusText(f.status), f.message})
}

const contentType = "application/json; charset=utf-8"

func statusText(status int) string {
	if status == http.StatusRequestEntityTooLarge {
		return "Payload Too Large" // as Node.js calls it
	}
	return http.StatusText(status)
}

var (
	mediaType  = regexp.MustCompile(`^\s*([\w!#$%&'*+.^|~-]+/[\w!#$%&'*+.^|~-]+)\s*((?:; *[\w!#$%&'*+.^` + "`" + `|~-]+=(?:"(?:[^"\\]|\\.)*"|[\w!#$%&'*+.^` + "`" + `|~-]+) *)*)$`)
	protoKey   = regexp.MustCompile(`"(?:_|\\u005[Ff])(?:_|\\u005[Ff])(?:p|\\u0070)(?:r|\\u0072)(?:o|\\u006[Ff])(?:t|\\u0074)(?:o|\\u006[Ff])(?:_|\\u005[Ff])(?:_|\\u005[Ff])"\s*:`)
	constructs = regexp.MustCompile(`"(?:c|\\u0063)(?:o|\\u006[Ff])(?:n|\\u006[Ee])(?:s|\\u0073)(?:t|\\u0074)(?:r|\\u0072)(?:u|\\u0075)(?:c|\\u0063)(?:t|\\u0074)(?:o|\\u006[Ff])(?:r|\\u0072)"\s*:`)
)

// readBody follows Fastify's rules for when there is a body and who reads it.
func readBody(r *http.Request, most int64) (any, error) {
	kind, typed := r.Header.Get("Content-Type"), len(r.Header.Values("Content-Type")) > 0
	switch {
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		return nil, nil
	case !typed && r.ContentLength == 0:
		return nil, nil
	case r.Method == http.MethodDelete && (!typed || r.ContentLength == 0 && r.Header.Get("Content-Length") == ""):
		return nil, nil
	}
	name := ""
	if m := mediaType.FindStringSubmatch(kind); m != nil {
		name = strings.ToLower(m[1])
	}
	isJSON := strings.Contains(name, "application/json") // Fastify 4 also takes application/jsonx
	if !isJSON && !strings.Contains(name, "text/plain") {
		if kind == "" {
			kind = "undefined"
		}
		return nil, failure{http.StatusUnsupportedMediaType, "FST_ERR_CTP_INVALID_MEDIA_TYPE", "Unsupported Media Type: " + kind}
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, most+1))
	if r.ContentLength > most || int64(len(b)) > most {
		return nil, failure{http.StatusRequestEntityTooLarge, "FST_ERR_CTP_BODY_TOO_LARGE", "Request body is too large"}
	}
	if err != nil {
		return nil, failure{status: http.StatusBadRequest, message: "aborted"}
	}
	text := decodeUTF8(b)
	if r.ContentLength >= 0 && int64(len(text)) != r.ContentLength { // Fastify 4 measures the decoded text
		return nil, failure{http.StatusBadRequest, "FST_ERR_CTP_INVALID_CONTENT_LENGTH", "Request body size did not match Content-Length"}
	}
	if !isJSON {
		return text, nil
	}
	if text == "" {
		return nil, failure{http.StatusBadRequest, "FST_ERR_CTP_EMPTY_JSON_BODY", "Body cannot be empty when content-type is set to 'application/json'"}
	}
	b = []byte(strings.TrimPrefix(text, "\ufeff"))
	v, err := parseJSON(b)
	if err != nil {
		return nil, failure{status: http.StatusBadRequest, message: err.Error()}
	}
	if (protoKey.Match(b) || constructs.Match(b)) && poisoned(v) {
		return nil, failure{status: http.StatusBadRequest, message: "Object contains forbidden prototype property"}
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
	if u, err := url.PathUnescape(s); err == nil && strings.ToValidUTF8(u, "") == u && u != "" {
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
