package codeview

import (
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Token is a piece of code with its kind: keyword, text, number, comment, name
// of a called function, or nothing.
type Token struct{ Kind, Text string }

func set(s string) map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(s) {
		m[w] = true
	}
	return m
}

var (
	keywordsJS   = set("async await break case catch class const continue default delete do else export extends finally for from function if import in instanceof interface let new null of return static super switch this throw true false try type typeof undefined var void while yield as enum implements private public readonly")
	keywordsGo   = set("break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false")
	keywordsRust = set("as async await break const continue crate dyn else enum extern false fn for if impl in let loop match mod move mut pub ref return self Self static struct super trait true type unsafe use where while")
)

// Highlight splits the lines of a part into tokens. It knows just enough of
// each language to color it, and never loses a character.
func (p Part) Highlight() [][]Token {
	words, quotes := keywordsJS, "\"'`"
	switch path.Ext(p.File) {
	case ".go":
		words = keywordsGo
	case ".rs":
		words, quotes = keywordsRust, "\""
	}
	raw := path.Ext(p.File) == ".go"
	lines := [][]Token{nil}
	add := func(kind, text string) {
		for i, l := range strings.Split(text, "\n") {
			if i > 0 {
				lines = append(lines, nil)
			}
			if l == "" {
				continue
			}
			cur := &lines[len(lines)-1]
			if k := len(*cur) - 1; k >= 0 && (*cur)[k].Kind == kind {
				(*cur)[k].Text += l
			} else {
				*cur = append(*cur, Token{kind, l})
			}
		}
	}
	s := p.Code
	for s != "" {
		n, kind := 0, ""
		r, size := utf8.DecodeRuneInString(s)
		switch {
		case strings.HasPrefix(s, "//"):
			n, kind = end(s, "\n"), "comment"
		case strings.HasPrefix(s, "/*"):
			n, kind = 2+after(s[2:], "*/"), "comment"
		case strings.ContainsRune(quotes, r):
			n, kind = quoted(s, raw && r == '`', r == '`'), "text"
		case unicode.IsDigit(r):
			n, kind = while(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }), "number"
		case unicode.IsLetter(r) || r == '_' || r == '$':
			n = while(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$' })
			if words[s[:n]] {
				kind = "keyword"
			} else if strings.HasPrefix(s[n:], "(") || strings.HasPrefix(s[n:], "!(") {
				kind = "call"
			}
		default:
			n = size
		}
		add(kind, s[:n])
		s = s[n:]
	}
	return lines
}

func end(s, mark string) int {
	if i := strings.Index(s, mark); i >= 0 {
		return i
	}
	return len(s)
}

func after(s, mark string) int { return min(len(s), end(s, mark)+len(mark)) }

func while(s string, f func(rune) bool) int {
	for i, r := range s {
		if !f(r) {
			return i
		}
	}
	return len(s)
}

// quoted finds the end of a text. Only some texts can go over several lines.
func quoted(s string, raw, multiline bool) int {
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\' && !raw:
			i++
		case s[i] == s[0]:
			return i + 1
		case s[i] == '\n' && !multiline:
			return i
		}
	}
	return len(s)
}
