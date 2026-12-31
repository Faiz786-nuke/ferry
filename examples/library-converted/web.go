package main

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"html"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	contentType = "application/json; charset=utf-8"
	largestJSON = 10 << 10
	largestForm = 100 << 10
)

// request is one call. The body is nil if nothing could read it.
type request struct {
	*http.Request
	w      http.ResponseWriter
	member member
	param  string
	body   any
}

// data sends a successful answer. All of them are wrapped, except the health
// check at exactly /health.
func (r *request) data(status int, v any) {
	if path, _, _ := strings.Cut(r.RequestURI, "?"); path != "/health" {
		v = map[string]any{"data": v}
	}
	sendJSON(r.w, status, contentType, v)
}

// failure is an error with the body that the client gets.
type failure struct {
	status int
	body   map[string]any
}

func (f failure) Error() string {
	s, _ := f.body["message"].(string)
	return s
}

// exception is one of NestJS's own, such as NotFoundException.
func exception(status int, message string) failure {
	return failure{status, map[string]any{"message": message, "error": http.StatusText(status), "statusCode": status}}
}

// refused is an error of the body parser, which has no name in its answer.
func refused(status int, message string) failure {
	return failure{status, map[string]any{"message": message, "statusCode": status}}
}

func (r *request) fail(err error) {
	var f failure
	if !errors.As(err, &f) {
		slog.Error("request failed", "err", err)
		f = refused(http.StatusInternalServerError, "Internal server error")
	}
	sendJSON(r.w, f.status, contentType, f.body)
}

// page is what Express answers outside of /api.
func (r *request) page() {
	path, _, _ := strings.Cut(fromLatin1(r.RequestURI), "?")
	r.w.Header().Set("Content-Security-Policy", "default-src 'none'")
	r.w.Header().Set("X-Content-Type-Options", "nosniff")
	r.w.Header().Set("Content-Type", "text/html; charset=utf-8")
	r.w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(r.w, "<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<title>Error</title>\n</head>\n<body>\n<pre>"+
		strings.ReplaceAll(html.EscapeString("Cannot "+r.Method+" "+encodeURL(path)), "&#34;", "&quot;")+"</pre>\n</body>\n</html>\n")
}

var notInURL = regexp.MustCompile(`[^!#$%&'()*+,\-./0-9:;=?@A-Z\[\]_a-z~]`)

// encodeURL escapes what can't be in an address and leaves escapes alone.
func encodeURL(s string) string { return notInURL.ReplaceAllStringFunc(s, url.QueryEscape) }

// fromLatin1 reads a header or address like Node.js does: each byte is a character.
func fromLatin1(s string) string {
	r := make([]rune, len(s))
	for i := range len(s) {
		r[i] = rune(s[i])
	}
	return string(r)
}

// readBody reads JSON and forms, and leaves other bodies alone.
func (r *request) readBody() error {
	if len(r.TransferEncoding) == 0 && r.Header.Get("Content-Length") == "" {
		return nil
	}
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" && kind != "application/x-www-form-urlencoded" {
		return nil
	}
	charset, form, most := strings.ToLower(params["charset"]), kind != "application/json", int64(largestJSON)
	if charset == "" {
		charset = "utf-8"
	}
	if form {
		most = largestForm
	}
	wrong := refused(http.StatusUnsupportedMediaType, `unsupported charset "`+strings.ToUpper(charset)+`"`)
	if form && charset != "utf-8" && charset != "iso-8859-1" || !form && !strings.HasPrefix(charset, "utf-") {
		return wrong
	}
	var body io.Reader = r.Body
	badStream := refused(http.StatusBadRequest, "incorrect header check")
	switch encoding := strings.ToLower(r.Header.Get("Content-Encoding")); encoding {
	case "", "identity":
		if r.ContentLength > most {
			return refused(http.StatusRequestEntityTooLarge, "request entity too large")
		}
	case "gzip":
		if body, err = gzip.NewReader(r.Body); err != nil {
			return badStream
		}
	case "deflate":
		if body, err = zlib.NewReader(r.Body); err != nil {
			return badStream
		}
	default:
		return refused(http.StatusUnsupportedMediaType, `unsupported content encoding "`+encoding+`"`)
	}
	b, err := io.ReadAll(io.LimitReader(body, most+1))
	switch {
	case err != nil:
		return refused(http.StatusBadRequest, "request aborted")
	case int64(len(b)) > most:
		return refused(http.StatusRequestEntityTooLarge, "request entity too large")
	}
	text, ok := decodeText(b, charset)
	switch {
	case !ok:
		return wrong
	case text == "":
		r.body = &object{m: map[string]any{}}
		return nil
	case form:
		return r.readForm(text)
	}
	r.body, err = strictJSON(text)
	if err != nil {
		return exception(http.StatusBadRequest, err.Error())
	}
	return nil
}

func (r *request) readForm(s string) error {
	n := strings.Count(s, "&") + 1
	if n > 1000 {
		return refused(http.StatusRequestEntityTooLarge, "too many parameters")
	}
	m, err := parseQuery(s, qsOptions{depth: 32, arrayLimit: max(100, n), strictDepth: true})
	if err != nil {
		return refused(http.StatusBadRequest, "The input exceeded the depth")
	}
	r.body = &object{m: m}
	return nil
}

var hashes = regexp.MustCompile(`#+`)

// strictJSON takes only objects and lists. Express finds the message for other
// values by parsing the text with # in the place of each character.
func strictJSON(s string) (any, error) {
	start := strings.TrimLeft(s, " \t\r\n")
	if start == "" || start[0] == '{' || start[0] == '[' {
		return parseJSON([]byte(s))
	}
	space := s[:len(s)-len(start)]
	_, err := parseJSON([]byte(space + strings.Repeat("#", units(start))))
	u := utf16.Encode([]rune(start))
	return nil, errors.New(hashes.ReplaceAllStringFunc(err.Error(), func(m string) string { return string(utf16.Decode(u[:len(m)])) }))
}

func decodeText(b []byte, charset string) (string, bool) {
	var order binary.ByteOrder = binary.LittleEndian
	switch charset {
	case "utf-8":
		return string(bytes.TrimPrefix(b, []byte("\uFEFF"))), true
	case "iso-8859-1":
		return fromLatin1(string(b)), true
	case "utf-16":
		if bytes.HasPrefix(b, []byte{0xFE, 0xFF}) {
			order = binary.BigEndian
		}
	case "utf-16le":
	case "utf-16be":
		order = binary.BigEndian
	default:
		return "", false
	}
	var u []uint16
	for ; len(b) > 1; b = b[2:] {
		u = append(u, order.Uint16(b))
	}
	return strings.TrimPrefix(string(utf16.Decode(u)), "\uFEFF"), true
}

// readQuery splits a query like the querystring module: a[b] is only a name.
func readQuery(raw string) map[string]any {
	out, n := map[string]any{}, 0
	for part := range strings.SplitSeq(raw, "&") {
		if n++; n > 1000 {
			break
		}
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		k, v = unescape(k), unescape(v)
		switch old := out[k].(type) {
		case nil:
			out[k] = v
		case []any:
			out[k] = append(old, v)
		default:
			out[k] = []any{old, v}
		}
	}
	return out
}

func unescape(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(n))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return decodeUTF8([]byte(b.String()))
}

// unescapeParam decodes a parameter in the path.
func unescapeParam(s string) (string, error) {
	d, err := url.PathUnescape(s)
	if err != nil || !utf8.ValidString(d) {
		return "", exception(http.StatusBadRequest, "Failed to decode param '"+s+"'")
	}
	return d, nil
}

// ascii says whether an address has only the bytes that Node.js accepts.
func ascii(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > 0x7f })
}
