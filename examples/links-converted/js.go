package main

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// object is a JSON object that remembers the order of its keys.
type object struct {
	keys []string
	m    map[string]any
	half bool // it holds half a character, such as \ud83d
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

// jsonParser reads JSON like JSON.parse, with the same error messages, because
// clients see them.
type jsonParser struct {
	s      string
	pos    int
	halves int
}

func parseJSON(b []byte) (any, error) {
	p := &jsonParser{s: decodeUTF8(b)}
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	if p.space(); p.pos < len(p.s) {
		return nil, p.at("Unexpected non-whitespace character after JSON")
	}
	return v, nil
}

// at says where the parser stopped, counted in UTF-16 units.
func (p *jsonParser) at(what string) error {
	before := p.s[:p.pos]
	line, last := 1, 0
	for i := 0; i < len(before); i++ {
		if before[i] == '\n' || before[i] == '\r' {
			if before[i] == '\r' && i+1 < len(before) && before[i+1] == '\n' {
				i++
			}
			line, last = line+1, i+1
		}
	}
	return fmt.Errorf("%s at position %d (line %d column %d)", what, units(before), line, units(before[last:])+1)
}

func units(s string) (n int) {
	for _, r := range s {
		if n++; r > 0xFFFF {
			n++
		}
	}
	return n
}

// unexpected describes the next character.
func (p *jsonParser) unexpected() error {
	if p.pos >= len(p.s) {
		return errors.New("Unexpected end of JSON input") //nolint:staticcheck // the text of the old service
	}
	switch c := p.s[p.pos]; {
	case c == '"':
		return p.at("Unexpected string in JSON")
	case c == '-' || c >= '0' && c <= '9':
		return p.at("Unexpected number in JSON")
	}
	if slices.Contains([]string{"NaN", "Infinity", "undefined", "[object Object]"}, p.s) {
		return fmt.Errorf("%q is not valid JSON", p.s)
	}
	u := utf16.Encode([]rune(p.s))
	at := units(p.s[:p.pos])
	token := string(utf16.Decode(u[at : at+1]))
	const around = 10
	from, to, before, after := 0, len(u), "", ""
	if len(u) > 2*around {
		if at >= around {
			from, before = at-around, "..."
		}
		if at < len(u)-around {
			to, after = at+around, "..."
		}
	}
	return fmt.Errorf(`Unexpected token '%s', %s"%s"%s is not valid JSON`, token, before, string(utf16.Decode(u[from:to])), after) //nolint:staticcheck // the text of the old service
}

func (p *jsonParser) space() {
	for p.pos < len(p.s) && strings.IndexByte(" \t\r\n", p.s[p.pos]) >= 0 {
		p.pos++
	}
}

func (p *jsonParser) next(c byte) bool {
	if p.space(); p.pos < len(p.s) && p.s[p.pos] == c {
		p.pos++
		return true
	}
	return false
}

func (p *jsonParser) value() (any, error) {
	p.space()
	if p.pos >= len(p.s) {
		return nil, p.unexpected()
	}
	switch c := p.s[p.pos]; {
	case c == '"':
		return p.text()
	case c == '-' || c >= '0' && c <= '9':
		return p.number()
	case c == 't':
		return true, p.word("true")
	case c == 'f':
		return false, p.word("false")
	case c == 'n':
		return nil, p.word("null")
	case c == '[':
		p.pos++
		list := []any{}
		if p.next(']') {
			return list, nil
		}
		for {
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			list = append(list, v)
			if p.next(']') {
				return list, nil
			}
			if !p.next(',') {
				return nil, p.at("Expected ',' or ']' after array element in JSON")
			}
		}
	case c == '{':
		return p.object()
	}
	return nil, p.unexpected()
}

func (p *jsonParser) object() (any, error) {
	p.pos++
	o, before := &object{m: map[string]any{}}, p.halves
	if p.next('}') {
		return o, nil
	}
	want := "Expected property name or '}' in JSON"
	for {
		if p.space(); p.pos >= len(p.s) || p.s[p.pos] != '"' {
			return nil, p.at(want)
		}
		k, err := p.text()
		if err != nil {
			return nil, err
		}
		if !p.next(':') {
			return nil, p.at("Expected ':' after property name in JSON")
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		o.set(k, v)
		if p.next('}') {
			o.half = p.halves > before
			return o, nil
		}
		if !p.next(',') {
			return nil, p.at("Expected ',' or '}' after property value in JSON")
		}
		want = "Expected double-quoted property name in JSON"
	}
}

func (p *jsonParser) word(w string) error {
	for i := range len(w) {
		if p.pos >= len(p.s) || p.s[p.pos] != w[i] {
			return p.unexpected()
		}
		p.pos++
	}
	return nil
}

func (p *jsonParser) digits() bool {
	from := p.pos
	for p.pos < len(p.s) && p.s[p.pos] >= '0' && p.s[p.pos] <= '9' {
		p.pos++
	}
	return p.pos > from
}

func (p *jsonParser) number() (any, error) {
	from := p.pos
	if p.s[p.pos] == '-' {
		p.pos++
	}
	zero := p.pos < len(p.s) && p.s[p.pos] == '0'
	if zero {
		p.pos++
		if p.pos < len(p.s) && p.s[p.pos] >= '0' && p.s[p.pos] <= '9' {
			return nil, p.at("Unexpected number in JSON")
		}
	} else if !p.digits() {
		return nil, p.at("No number after minus sign in JSON")
	}
	if p.pos < len(p.s) && p.s[p.pos] == '.' {
		if p.pos++; !p.digits() {
			return nil, p.at("Unterminated fractional number in JSON")
		}
	}
	if p.pos < len(p.s) && (p.s[p.pos] == 'e' || p.s[p.pos] == 'E') {
		if p.pos++; p.pos < len(p.s) && (p.s[p.pos] == '+' || p.s[p.pos] == '-') {
			p.pos++
		}
		if !p.digits() {
			return nil, p.at("Exponent part is missing a number in JSON")
		}
	}
	f, _ := strconv.ParseFloat(p.s[from:p.pos], 64) // too large becomes Infinity
	return f, nil
}

func (p *jsonParser) text() (string, error) {
	p.pos++
	var b strings.Builder
	for {
		if p.pos >= len(p.s) {
			return "", p.at("Unterminated string in JSON")
		}
		c := p.s[p.pos]
		switch {
		case c == '"':
			p.pos++
			return b.String(), nil
		case c < 0x20:
			return "", p.at("Bad control character in string literal in JSON")
		case c != '\\':
			r, n := utf8.DecodeRuneInString(p.s[p.pos:])
			b.WriteRune(r)
			p.pos += n
			continue
		}
		p.pos++
		if p.pos >= len(p.s) {
			return "", p.unexpected()
		}
		if i := strings.IndexByte(`"\/bfnrt`, p.s[p.pos]); i >= 0 {
			b.WriteByte("\"\\/\b\f\n\r\t"[i])
			p.pos++
			continue
		}
		if p.s[p.pos] != 'u' {
			return "", p.at("Bad escaped character in JSON")
		}
		p.pos++
		r, err := p.hex()
		if err != nil {
			return "", err
		}
		paired := utf16.IsSurrogate(r) && strings.HasPrefix(p.s[p.pos:], `\u`)
		if paired {
			back := p.pos
			p.pos += 2
			low, err := p.hex()
			if err != nil {
				return "", err
			}
			if r = utf16.DecodeRune(r, low); r == utf8.RuneError {
				p.pos = back
			}
		}
		if half := r == utf8.RuneError && paired; half || utf16.IsSurrogate(r) {
			p.halves++
		}
		b.WriteRune(r) // half a character becomes U+FFFD, as it does on the way to the database
	}
}

func (p *jsonParser) hex() (rune, error) {
	var r rune
	for range 4 {
		if p.pos >= len(p.s) {
			return 0, p.at("Bad Unicode escape in JSON")
		}
		d, err := strconv.ParseUint(p.s[p.pos:p.pos+1], 16, 8)
		if err != nil {
			return 0, p.at("Bad Unicode escape in JSON")
		}
		r = r<<4 | rune(d)
		p.pos++
	}
	return r, nil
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

// stringify is JSON.stringify.
func stringify(v any) string {
	var b bytes.Buffer
	write(&b, v)
	return b.String()
}

func write(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			b.WriteString("null")
		} else {
			b.WriteString(numberText(x))
		}
	case string:
		b.WriteByte('"')
		for _, r := range x {
			switch i := strings.IndexRune("\"\\\b\f\n\r\t", r); {
			case i >= 0:
				b.WriteString([]string{`\"`, `\\`, `\b`, `\f`, `\n`, `\r`, `\t`}[i])
			case r < 0x20:
				fmt.Fprintf(b, `\u%04x`, r)
			default:
				b.WriteRune(r)
			}
		}
		b.WriteByte('"')
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			write(b, e)
		}
		b.WriteByte(']')
	case *object:
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			write(b, k)
			b.WriteByte(':')
			write(b, x.m[k])
		}
		b.WriteByte('}')
	}
}
