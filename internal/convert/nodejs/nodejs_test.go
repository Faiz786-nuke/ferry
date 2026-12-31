package nodejs

import (
	"slices"
	"testing"
)

func TestMatcher(t *testing.T) {
	m := NewMatcher([]Route{{Method: "GET", Path: "/orders/latest"}, {Method: "GET", Path: "/orders/:id"}, {Method: "DELETE", Path: `/orders/:id(\d+)`}, {Method: "GET", Path: "/files/*path"},
		{Method: "GET", Path: "/v{/:n}/x"}, {Method: "GET", Path: "/old/:a?"}, {Method: "*", Path: "/any"}, {Method: "GET", Pattern: `/^\/re\d+$/`}, {Method: "GET", Path: "/"}})
	for in, want := range map[[2]string]int{
		{"GET", "/orders/latest"}: 0, {"GET", "/orders/7?x=/a"}: 1, {"GET", "/ORDERS/7/"}: 1, {"HEAD", "/orders/7"}: 1, {"GET", "/orders/7/x"}: -1,
		{"DELETE", "/orders/7"}: 2, {"DELETE", "/orders/x"}: -1, {"GET", "/files/a/b.c"}: 3, {"GET", "/v/x"}: 4, {"GET", "/v/2/x"}: 4,
		{"PUT", "/any"}: 6, {"GET", "/re12"}: 7, {"GET", "/re"}: -1, {"GET", "/"}: 8, {"POST", "/orders/7"}: -1, {"GET", "/old/1"}: 5,
	} {
		if got := m.Find(in[0], in[1]); got != want {
			t.Errorf("%v: route %d, want %d", in, got, want)
		}
	}
}

func TestGaps(t *testing.T) {
	src := "/* 漢😀 */ f();\nfunction f(x) { if (x) { a(); } else { b(); } }\nfunction g() { c(); }\n"
	pos := func(sub string) int {
		u, w := utf16(src), utf16(sub)
		for i := range u {
			if i+len(w) <= len(u) && slices.Equal(u[i:i+len(w)], w) {
				return i
			}
		}
		t.Fatalf("no %q", sub)
		return 0
	}
	n := len(utf16(src))
	whole, thenB, elseB, g := [3]int{0, n, 1}, pos("{ a();"), pos("else {"), pos("function g")
	fEnd := pos("\nfunction g")
	c := NewCoverage()
	c.Learn(map[string]Source{"x.js": {Text: src}})
	c.Add(-1, Ran{{File: "x.js", Functions: [][][3]int{{whole}, {{pos("function f"), fEnd, 0}}, {{g, n - 1, 0}}}}})
	c.Add(4, Ran{{File: "x.js", Functions: [][][3]int{{{pos("function f"), fEnd, 1}, {thenB, elseB, 0}}}}})
	gaps := c.Gaps()
	if len(gaps) != 2 || gaps[0].Code != "{ a(); }" || gaps[0].Line != 2 || !slices.Equal(gaps[0].Next, []int{4}) || gaps[1].Line != 3 {
		t.Errorf("%+v", gaps)
	}
}

func TestSourceMap(t *testing.T) {
	// Two lines: the first was added by the compiler, the second is line 3 of
	// src/a.ts, and from column 10 on it is line 5.
	c := NewCoverage()
	c.Learn(map[string]Source{"dist/a.js": {Text: "var help;\nif (x) {} else { boom(); }\n", Map: `{"sources":["../src/a.ts"],"mappings":";AAEA,UAEA"}`}})
	c.Add(0, Ran{{File: "dist/a.js", Functions: [][][3]int{{{0, 37, 1}, {25, 36, 0}, {0, 9, 0}}}}})
	g := c.Gaps()
	if len(g) != 1 || g[0].File != "src/a.ts" || g[0].Line != 5 {
		t.Errorf("%+v", g)
	}
	if l := c.Lines([]int{0}); len(l) != 1 || l[0] != (Lines{"src/a.ts", 3, 5}) {
		t.Errorf("%+v", l)
	}
	c.Add(0, Ran{{File: "dist/b.js", Functions: [][][3]int{{{0, 5, 1}}}}})
	if m := c.Missing(); len(m) != 1 {
		t.Errorf("a file without source went unnoticed: %v", m)
	}
}
