package codeview

import (
	"reflect"
	"strings"
	"testing"
)

func TestSplit(t *testing.T) {
	own, shared := Split([][]Span{{{"a.js", 1, 3}, {"a.js", 10, 12}}, {{"a.js", 1, 2}, {"a.js", 12, 14}}, nil})
	if want := []Span{{"a.js", 1, 2}, {"a.js", 12, 12}}; !reflect.DeepEqual(shared, want) {
		t.Errorf("shared %v", shared)
	}
	if want := [][]Span{{{"a.js", 3, 3}, {"a.js", 10, 11}}, {{"a.js", 13, 14}}, nil}; !reflect.DeepEqual(own, want) {
		t.Errorf("own %v", own)
	}
	if own, shared = Split([][]Span{{{"a.js", 1, 3}}}); shared != nil || len(own[0]) != 1 {
		t.Errorf("a single route: %v %v", own, shared)
	}
}

func TestFunctions(t *testing.T) {
	f := Files{"a.go": "package a\n\n// F is\n// good.\nfunc F() {\n\tx()\n}\n\nvar y = 1\n",
		"a.rs": "/// Doc\n#[x]\npub async fn f(\n    a: u8,\n) -> u8 {\n    if a {\n    }\n}\n\nimpl A {\n    fn g() {\n        h()\n    }\n\n    fn one() {}\n}\n"}
	for _, c := range []struct{ in, want Span }{
		{Span{"a.go", 6, 6}, Span{"a.go", 3, 7}}, {Span{"a.go", 9, 9}, Span{"a.go", 9, 9}},
		{Span{"a.rs", 6, 6}, Span{"a.rs", 1, 8}}, {Span{"a.rs", 12, 12}, Span{"a.rs", 11, 13}}, {Span{"a.rs", 15, 15}, Span{"a.rs", 15, 15}},
	} {
		if got := f.Functions([]Span{c.in}); len(got) != 1 || got[0] != c.want {
			t.Errorf("%v: %v, want %v", c.in, got, c.want)
		}
	}
}

func TestCut(t *testing.T) {
	f := Files{"a.js": "one\ntwo\n  }\n"}
	got := f.Cut([]Span{{"a.js", 1, 2}, {"a.js", 3, 3}, {"a.js", 9, 9}}, map[Span]bool{{"a.js", 2, 2}: true})
	if len(got) != 1 || strings.Contains(got[0].Code, "two") || !strings.HasPrefix(got[0].Code, "one\n") {
		t.Errorf("%+v", got)
	}
}

func FuzzHighlight(f *testing.F) {
	for _, s := range []string{"const a = `x\ny`; // c", "let c = 'a; b(1)", `"\"`, "/* x", "fn f<'a>(x: &'a str) { g!(1) }", "é\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, name := range []string{"a.js", "a.go", "a.rs"} {
			var b strings.Builder
			for i, l := range (Part{File: name, Code: s}).Highlight() {
				if i > 0 {
					b.WriteByte('\n')
				}
				for _, t := range l {
					b.WriteString(t.Text)
				}
			}
			if b.String() != s {
				t.Errorf("%s: %q became %q", name, s, b.String())
			}
		}
	})
}
