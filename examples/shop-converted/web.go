package main

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// problem is an error that the client may see.
type problem struct {
	status  int
	message string
	fields  fields
}

func (p problem) Error() string { return p.message }

var errNotFound = problem{status: http.StatusNotFound, message: "not found"}

// fields keeps its order in JSON.
type fields []struct{ name, text string }

func (f fields) MarshalJSON() ([]byte, error) {
	b := []byte("{")
	for i, x := range f {
		if i > 0 {
			b = append(b, ',')
		}
		k, err := json.Marshal(x.name)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(x.text)
		if err != nil {
			return nil, err
		}
		b = append(append(append(b, k...), ':'), v...)
	}
	return append(b, '}'), nil
}

const contentType = "application/json; charset=utf-8"

func (r *request) send(status int, v any) { sendJSON(r.w, status, contentType, v) }

func fail(w http.ResponseWriter, err error) {
	var p problem
	if !errors.As(err, &p) {
		slog.Error("request failed", "err", err)
		p = problem{status: http.StatusInternalServerError, message: "internal"}
	}
	sendJSON(w, p.status, contentType, struct {
		Error  string `json:"error"`
		Fields fields `json:"fields,omitempty"`
	}{p.message, p.fields})
}

// stamp is a time as toISOString writes it.
type stamp time.Time

func (t stamp) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Time(t).UTC().Format("2006-01-02T15:04:05.000Z") + `"`), nil
}

const maxBody = 20 << 10

var (
	errParse    = problem{status: http.StatusBadRequest, message: "invalid JSON"}
	errTooLarge = problem{status: http.StatusRequestEntityTooLarge, message: "too large"}
	errMedia    = problem{status: http.StatusUnsupportedMediaType, message: "bad request"}
	errRequest  = problem{status: http.StatusBadRequest, message: "bad request"}
)

// readJSON does what express.json does. A request without a JSON body isn't an
// error here.
func readJSON(r *http.Request) (any, error) {
	if len(r.TransferEncoding) == 0 && r.Header.Get("Content-Length") == "" {
		return absent{}, nil
	}
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		return absent{}, nil
	}
	charset := strings.ToLower(params["charset"])
	if charset == "" {
		charset = "utf-8"
	}
	if !strings.HasPrefix(charset, "utf-") {
		return nil, errMedia
	}
	var body io.Reader = r.Body
	switch strings.ToLower(r.Header.Get("Content-Encoding")) {
	case "", "identity":
		if r.ContentLength > maxBody {
			return nil, errTooLarge
		}
	case "gzip":
		if body, err = gzip.NewReader(r.Body); err != nil {
			return nil, errRequest
		}
	case "deflate":
		if body, err = zlib.NewReader(r.Body); err != nil {
			return nil, errRequest
		}
	default:
		return nil, errMedia
	}
	b, err := io.ReadAll(io.LimitReader(body, maxBody+1))
	if err != nil {
		return nil, errRequest
	}
	if len(b) > maxBody {
		return nil, errTooLarge
	}
	if len(b) == 0 {
		return map[string]any{}, nil
	}
	if b, err = decodeText(b, charset); err != nil {
		return nil, err
	}
	// Only objects and lists are accepted.
	if t := bytes.TrimLeft(b, " \t\r\n"); len(t) == 0 || t[0] != '{' && t[0] != '[' {
		return nil, errParse
	}
	if !json.Valid(b) {
		return nil, errParse
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if d.Decode(&v) != nil {
		return nil, errParse
	}
	return floats(v), nil
}

// floats changes the numbers to float64. A number that is too large becomes
// Infinity, as in JavaScript.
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
		return nil, errMedia
	}
	var u []uint16
	for ; len(b) > 1; b = b[2:] {
		u = append(u, order.Uint16(b))
	}
	return []byte(strings.TrimPrefix(string(utf16.Decode(u)), "\uFEFF")), nil
}

// query reads a query string like Node's querystring: "+" is a space, a broken
// escape stays as it is, and brackets have no meaning.
func query(raw string) map[string][]string {
	out := map[string][]string{}
	for part := range strings.SplitSeq(raw, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		k = unescape(k)
		out[k] = append(out[k], unescape(v))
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
	return strings.ToValidUTF8(b.String(), "\uFFFD")
}

// value is String(query.name): several values are joined with commas.
func value(q map[string][]string, name, missing string) string {
	if v, ok := q[name]; ok {
		return strings.Join(v, ",")
	}
	return missing
}

// leadingInt is parseInt(s, 10) || otherwise.
func leadingInt(s string, otherwise float64) float64 {
	s = strings.TrimLeftFunc(s, isSpace)
	end := 0
	if end < len(s) && (s[end] == '-' || s[end] == '+') {
		end++
	}
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	n, err := strconv.ParseFloat(s[:end], 64)
	if err != nil && !math.IsInf(n, 0) || n == 0 {
		return otherwise
	}
	return n
}

// isSpace is what trim and \s mean in JavaScript.
func isSpace(r rune) bool {
	switch {
	case r >= '\t' && r <= '\r', r == ' ', r == 0xA0, r == 0x1680, r >= 0x2000 && r <= 0x200A, r == 0x2028, r == 0x2029, r == 0x202F, r == 0x205F, r == 0x3000, r == 0xFEFF:
		return true
	}
	return false
}

func units(s string) int { return len(utf16.Encode([]rune(s))) }

// round is Math.round. The conversion keeps the compiler from joining the
// multiplication before it with the addition, which rounds differently.
func round(x float64) float64 { return math.Floor(float64(x) + 0.5) }

func cents(price string) (float64, error) {
	p, err := strconv.ParseFloat(price, 64)
	return round(float64(p * 100)), err
}
