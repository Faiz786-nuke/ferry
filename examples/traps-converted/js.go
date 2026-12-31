package main

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// These helpers repeat what JavaScript does with values of any type. A value is
// nil (null), missing{} (undefined), bool, float64, string, []any or
// map[string]any.

type missing struct{}

var errType = errors.New("TypeError")

// field is body[name].
func field(body any, name string) any {
	if m, ok := body.(map[string]any); ok {
		if v, ok := m[name]; ok {
			return v
		}
	}
	return missing{}
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil, missing:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	}
	return true
}

func numberText(x float64) string {
	switch {
	case x == 0:
		return "0" // also for -0
	case math.IsNaN(x):
		return "NaN"
	case math.IsInf(x, 0):
		return strings.TrimPrefix(strconv.FormatFloat(x, 'f', -1, 64)[:1], "+") + "Infinity"
	}
	b, _ := json.Marshal(x) // uses the format of JavaScript
	return string(b)
}

// text is String(v). It fails for objects whose own toString isn't a function.
func text(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "null", nil
	case missing:
		return "undefined", nil
	case bool:
		return strconv.FormatBool(x), nil
	case float64:
		return numberText(x), nil
	case string:
		return x, nil
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e == nil {
				continue
			}
			var err error
			if parts[i], err = text(e); err != nil {
				return "", err
			}
		}
		return strings.Join(parts, ","), nil
	case map[string]any:
		if _, own := x["toString"]; own {
			return "", errType
		}
	}
	return "[object Object]", nil
}

var decimal = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?`)

// number is Number(v).
func number(v any) (float64, error) {
	switch x := v.(type) {
	case nil:
		return 0, nil
	case missing:
		return math.NaN(), nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case float64:
		return x, nil
	case string:
		return textNumber(x), nil
	}
	s, err := text(v)
	return textNumber(s), err
}

func textNumber(s string) float64 {
	s = strings.TrimFunc(s, isSpace)
	switch s {
	case "":
		return 0
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if len(s) > 2 && s[0] == '0' && strings.ContainsRune("xXoObB", rune(s[1])) {
		base := map[byte]int{'x': 16, 'o': 8, 'b': 2}[s[1]|0x20]
		if n, ok := new(big.Int).SetString(s[2:], base); ok && n.Sign() >= 0 && !strings.ContainsAny(s, "+_") {
			f, _ := new(big.Float).SetInt(n).Float64()
			return f
		}
		return math.NaN()
	}
	if decimal.FindString(s) != s {
		return math.NaN()
	}
	n, _ := strconv.ParseFloat(s, 64) // too large numbers become Infinity
	return n
}

// twoDecimals is +x.toFixed(2). An exact half goes up, away from zero.
func twoDecimals(x float64) float64 {
	if math.IsNaN(x) || math.Abs(x) >= 1e21 {
		return x
	}
	r := new(big.Rat).SetFloat64(math.Abs(x))
	r.Mul(r, big.NewRat(100, 1)).Add(r, big.NewRat(1, 2))
	n := new(big.Int).Quo(r.Num(), r.Denom())
	f, _ := new(big.Rat).SetFrac(n, big.NewInt(100)).Float64()
	return math.Copysign(f, x)
}

// jsonNumber writes a number like JSON.stringify, which has null for NaN and
// Infinity.
type jsonNumber float64

func (n jsonNumber) MarshalJSON() ([]byte, error) {
	if x := float64(n); !math.IsNaN(x) && !math.IsInf(x, 0) {
		return []byte(numberText(x)), nil
	}
	return []byte("null"), nil
}

// isSpace is what trim and \s mean in JavaScript.
func isSpace(r rune) bool {
	switch {
	case r >= '\t' && r <= '\r', r == ' ', r == 0xA0, r == 0x1680, r >= 0x2000 && r <= 0x200A:
		return true
	case r == 0x2028, r == 0x2029, r == 0x202F, r == 0x205F, r == 0x3000, r == 0xFEFF:
		return true
	}
	return false
}

// halves is a text in the units of JavaScript. Half an emoji is possible.
type halves []uint16

func (h halves) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(h); i++ {
		r := rune(h[i])
		if utf16.IsSurrogate(r) {
			if i+1 < len(h) {
				if pair := utf16.DecodeRune(r, rune(h[i+1])); pair != utf8.RuneError {
					b.WriteRune(pair)
					i++
					continue
				}
			}
			b.WriteString(`\u` + strconv.FormatInt(int64(r), 16))
			continue
		}
		q, err := json.Marshal(string(r))
		if err != nil {
			return nil, err
		}
		b.Write(q[1 : len(q)-1])
	}
	b.WriteByte('"')
	return []byte(b.String()), nil
}

// readHalves reads a JSON text without replacing half an emoji.
func readHalves(raw []byte) (h halves) {
	s := string(raw[1 : len(raw)-1])
	for len(s) > 0 {
		if s[0] != '\\' {
			r, n := utf8.DecodeRuneInString(s)
			h = utf16.AppendRune(h, r)
			s = s[n:]
			continue
		}
		if s[1] == 'u' {
			n, _ := strconv.ParseUint(s[2:6], 16, 16)
			h, s = append(h, uint16(n)), s[6:]
			continue
		}
		h = append(h, uint16(map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', 'b': '\b', 'f': '\f', '"': '"', '\\': '\\', '/': '/'}[s[1]]))
		s = s[2:]
	}
	return h
}

var component = strings.NewReplacer("+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*")

// encodeComponent is encodeURIComponent.
func encodeComponent(s string) string { return component.Replace(url.QueryEscape(s)) }
