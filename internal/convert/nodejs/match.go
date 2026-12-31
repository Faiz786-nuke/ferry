package nodejs

import (
	"encoding/hex"
	"regexp"
	"strings"
)

// Matcher finds the route of a request, the way Express does: the first route
// that fits wins. Fastify's routes arrive sorted so that this is true as well.
type Matcher struct {
	routes []Route
	res    []*regexp.Regexp // nil if the pattern can't be read
}

// NewMatcher prepares the routes, in the order they were added.
func NewMatcher(routes []Route) *Matcher {
	m := &Matcher{routes: routes}
	for _, r := range routes {
		m.res = append(m.res, compile(r))
	}
	return m
}

var encoded = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

var param = regexp.MustCompile(`^:(\w+)(\((?:\\.|[^()\\])+\))?`)

func compile(r Route) *regexp.Regexp {
	if r.Match != "" {
		re, _ := regexp.Compile(r.Match)
		return re
	}
	if r.Path == "" { // such as /^\/re\d+$/i
		end := strings.LastIndex(r.Pattern, "/")
		if end < 1 {
			return nil
		}
		s := r.Pattern[1:end]
		if strings.Contains(r.Pattern[end:], "i") {
			s = "(?i)" + s
		}
		re, _ := regexp.Compile(s)
		return re
	}
	var b strings.Builder
	b.WriteString("(?i)^")
	for p := strings.TrimSuffix(r.Path, "/"); p != ""; {
		if m := param.FindStringSubmatch(p); m != nil {
			if m[2] != "" {
				b.WriteString(m[2])
			} else {
				b.WriteString(`([^/]+?)`)
			}
			p = p[len(m[0]):]
			continue
		}
		switch c := p[0]; c {
		case '*': // Express 5 names it
			b.WriteString(`(.*)`)
			p = strings.TrimLeft(p[1:], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_")
			continue
		case '{':
			b.WriteString("(?:")
		case '}':
			b.WriteString(")?")
		case '?':
			b.WriteString("?")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
		p = p[1:]
	}
	b.WriteString("/?$")
	re, _ := regexp.Compile(b.String())
	return re
}

// Find returns the index of the route, or -1.
func (m *Matcher) Find(method, target string) int {
	path, _, _ := strings.Cut(target, "?")
	plain := encoded.ReplaceAllStringFunc(path, func(c string) string {
		b, _ := hex.DecodeString(c[1:])
		if strings.IndexByte("%#$&+,/:;=?@", b[0]) >= 0 {
			return c
		}
		return string(b)
	})
	for i, r := range m.routes {
		path := path
		if r.Match != "" { // Fastify decodes first, but not characters with a meaning
			path = plain
			t := path
			switch r.Trim {
			case "one":
				t = strings.TrimSuffix(path, "/")
			case "all":
				t = strings.TrimRight(path, "/")
			}
			if t != "" {
				path = t
			}
		}
		if m.res[i] != nil && (r.Method == method || r.Method == "*" || r.Method == "GET" && method == "HEAD") && m.res[i].MatchString(path) {
			return i
		}
	}
	return -1
}
