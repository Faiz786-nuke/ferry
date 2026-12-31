package main

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/binary"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// status is an error that Express answers with a small page.
type status int

func (s status) Error() string {
	if s == http.StatusRequestEntityTooLarge {
		return "Payload Too Large" // Go has another name for it
	}
	return http.StatusText(int(s))
}

const (
	jsonType = "application/json; charset=utf-8"
	htmlType = "text/html; charset=utf-8"
	textType = "text/plain; charset=utf-8"
)

func (r *request) json(status int, v any) error {
	sendJSON(r.w, status, jsonType, v)
	return nil
}

func (r *request) send(status int, contentType, body string) error {
	r.w.Header().Set("Content-Type", contentType)
	r.w.WriteHeader(status)
	_, err := io.WriteString(r.w, body)
	return err
}

// page is what Express sends for errors.
func (r *request) page(status int, message string) {
	r.w.Header().Set("Content-Security-Policy", "default-src 'none'")
	r.w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = r.send(status, htmlType, "<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<title>Error</title>\n</head>\n<body>\n<pre>"+
		escape(message)+"</pre>\n</body>\n</html>\n")
}

func escape(s string) string { return strings.ReplaceAll(html.EscapeString(s), "&#34;", "&quot;") }

func (r *request) fail(err error) {
	var s status
	if !errors.As(err, &s) {
		slog.Error("request failed", "err", err)
		s = http.StatusInternalServerError
	}
	r.page(int(s), s.Error())
}

var notInURL = regexp.MustCompile(`[^!#$%&'()*+,\-./0-9:;=?@A-Z\[\]_a-z~]|%[^0-9A-Fa-f]|%[0-9A-Fa-f][^0-9A-Fa-f]|%.?$`)

// encodeURL escapes what can't be in an address and leaves escapes alone.
func encodeURL(s string) string {
	return notInURL.ReplaceAllStringFunc(s, func(m string) string {
		var b strings.Builder
		for _, c := range []byte(m) {
			if c == '%' || c <= ' ' || c >= 0x7F || strings.IndexByte("\"<>\\^`{|}", c) >= 0 {
				b.WriteString("%" + strings.ToUpper(strconv.FormatInt(int64(c)|0x100, 16)[1:]))
			} else {
				b.WriteByte(c)
			}
		}
		return b.String()
	})
}

const maxBody = 100 << 10

// readBody does what express.json and express.urlencoded do: without a body
// of these types it is an empty object.
func (r *request) readBody() error {
	r.body = map[string]any{}
	if len(r.TransferEncoding) == 0 && r.Header.Get("Content-Length") == "" {
		return nil
	}
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" && kind != "application/x-www-form-urlencoded" {
		return nil
	}
	form, charset := kind != "application/json", strings.ToLower(params["charset"])
	if charset == "" {
		charset = "utf-8"
	}
	if form && charset != "utf-8" || !strings.HasPrefix(charset, "utf-") {
		return status(http.StatusUnsupportedMediaType)
	}
	var body io.Reader = r.Body
	switch strings.ToLower(r.Header.Get("Content-Encoding")) {
	case "", "identity":
		if r.ContentLength > maxBody {
			return status(http.StatusRequestEntityTooLarge)
		}
	case "gzip":
		if body, err = gzip.NewReader(r.Body); err != nil {
			return status(http.StatusBadRequest)
		}
	case "deflate":
		if body, err = zlib.NewReader(r.Body); err != nil {
			return status(http.StatusBadRequest)
		}
	default:
		return status(http.StatusUnsupportedMediaType)
	}
	b, err := io.ReadAll(io.LimitReader(body, maxBody+1))
	switch {
	case err != nil:
		return status(http.StatusBadRequest)
	case len(b) > maxBody:
		return status(http.StatusRequestEntityTooLarge)
	case len(b) == 0:
		return nil
	case form:
		return r.readForm(string(bytes.TrimPrefix(b, []byte("\uFEFF"))))
	}
	if b, err = decodeText(b, charset); err != nil {
		return err
	}
	if t := bytes.TrimLeft(b, " \t\r\n"); len(t) == 0 || t[0] != '{' && t[0] != '[' || !json.Valid(b) {
		return status(http.StatusBadRequest)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&r.body); err != nil {
		return status(http.StatusBadRequest)
	}
	r.body = floats(r.body)
	_ = json.Unmarshal(b, &r.raw) // fails for a list, which has no names
	return nil
}

func (r *request) readForm(s string) error {
	n := strings.Count(s, "&") + 1
	if n > 1000 {
		return status(http.StatusRequestEntityTooLarge)
	}
	m, err := parseQuery(s, qsOptions{depth: 32, arrayLimit: max(100, n), strictDepth: true})
	if err != nil {
		return status(http.StatusBadRequest)
	}
	r.body = m
	return nil
}

// floats changes the numbers to float64. A number that is too large becomes
// Infinity.
func floats(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k := range x {
			x[k] = floats(x[k])
		}
	case []any:
		for i := range x {
			x[i] = floats(x[i])
		}
	case json.Number:
		f, _ := strconv.ParseFloat(x.String(), 64)
		return f
	}
	return v
}

func decodeText(b []byte, charset string) ([]byte, error) {
	var order binary.ByteOrder = binary.LittleEndian
	switch charset {
	case "utf-8":
		return bytes.TrimPrefix(b, []byte("\uFEFF")), nil
	case "utf-16":
		if bytes.HasPrefix(b, []byte{0xFE, 0xFF}) {
			order = binary.BigEndian
		}
	case "utf-16le":
	case "utf-16be":
		order = binary.BigEndian
	default:
		return nil, status(http.StatusUnsupportedMediaType)
	}
	var u []uint16
	for ; len(b) > 1; b = b[2:] {
		u = append(u, order.Uint16(b))
	}
	return []byte(strings.TrimPrefix(string(utf16.Decode(u)), "\uFEFF")), nil
}

// halves is a text field of the body in JavaScript's units.
func (r *request) halves(name string, v string) halves {
	if raw := r.raw[name]; len(raw) > 1 && raw[0] == '"' {
		return readHalves(raw)
	}
	return utf16.Encode([]rune(v))
}

var (
	mediaType  = regexp.MustCompile(`^\s*([^\s/;]+)/([^;\s]+)\s*(?:;(.*))?$`)
	floatStart = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?`)
)

// accepts returns the type that the client likes most, or "".
func (r *request) accepts(types ...string) string {
	header := strings.Join(r.Header.Values("Accept"), ", ")
	if header == "" {
		return types[0]
	}
	type choice struct {
		q             float64
		fit, at, mine int
	}
	var best []choice
	for mine, t := range types {
		c := choice{mine: mine, at: -1}
		for at, part := range splitQuoted(header, ',') {
			m := mediaType.FindStringSubmatch(strings.TrimSpace(part))
			if m == nil {
				continue
			}
			q, plain := quality(m[3])
			main, sub, _ := strings.Cut(t, "/")
			fit := 0
			if strings.EqualFold(m[1], main) {
				fit += 4
			} else if m[1] != "*" {
				continue
			}
			if strings.EqualFold(m[2], sub) {
				fit += 2
			} else if m[2] != "*" {
				continue
			}
			if !plain { // asks for a parameter that our types don't have
				continue
			}
			if fit > c.fit || fit == c.fit && (q > c.q || q == c.q && at > c.at) {
				c = choice{q, fit, at, mine}
			}
		}
		if c.q > 0 {
			best = append(best, c)
		}
	}
	if len(best) == 0 {
		return ""
	}
	return types[slices.MinFunc(best, func(a, b choice) int {
		switch {
		case a.q != b.q:
			return int(math.Copysign(1, b.q-a.q))
		case a.fit != b.fit:
			return b.fit - a.fit
		case a.at != b.at:
			return a.at - b.at
		}
		return a.mine - b.mine
	}).mine]
}

func quality(params string) (q float64, plain bool) {
	if params == "" {
		return 1, true
	}
	plain = true
	for _, p := range splitQuoted(params, ';') {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		if len(v) > 1 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		if strings.EqualFold(k, "q") {
			q, _ := strconv.ParseFloat(floatStart.FindString(strings.TrimSpace(v)), 64)
			return q, plain
		}
		plain = plain && (v == "" || v == "*")
	}
	return 1, plain
}

func splitQuoted(s string, by byte) (out []string) {
	quoted, from := false, 0
	for i := range len(s) {
		switch s[i] {
		case '"':
			quoted = !quoted
		case by:
			if !quoted {
				out, from = append(out, s[from:i]), i+1
			}
		}
	}
	return append(out, s[from:])
}

func unescapePath(s string) (string, error) {
	d, err := url.PathUnescape(s)
	if err != nil || !utf8.ValidString(d) {
		return "", status(http.StatusBadRequest)
	}
	return d, nil
}
