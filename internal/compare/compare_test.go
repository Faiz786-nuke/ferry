package compare

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDiff(t *testing.T) {
	r := Rules{Headers: []string{"content-type"}, IgnoreFields: []string{"at", "items.*.seen"}}
	h := http.Header{"Content-Type": {"application/json"}}
	res := func(body string) Response { return Response{200, h, []byte(body)} }
	for _, c := range []struct{ a, b, want string }{
		{`{"a":1,"b":2}`, `{ "b":2, "a":1 }`, ""},
		{`{"a":1,"at":"x"}`, `{"a":1,"at":"y"}`, ""},
		{`{"a":1,"at":"x"}`, `{"a":1}`, ""},
		{`{"items":[{"id":1,"seen":1}]}`, `{"items":[{"id":1,"seen":2}]}`, ""},
		{`{"a":1}`, `{"a":2}`, "a differs"},
		{`{"a":1}`, `{"a":"1"}`, "a differs"},
		{`{"a":null}`, `{}`, "a is missing"},
		{`{}`, `{"a":null}`, "a is new"},
		{`[1,2]`, `[2,1]`, "0 differs, 1 differs"},
		{`[1]`, `[1,2]`, "body has another length or type"},
		{`{"a":{"b":[]}}`, `{"a":{"b":{}}}`, "a.b has another length or type"},
		{`{"id":9007199254740993}`, `{"id":9007199254740992}`, "id differs"},
		{`text`, `other`, "body differs"},
	} {
		if got := Diff(res(c.a), res(c.b), r); got != c.want {
			t.Errorf("%s vs %s: got %q, want %q", c.a, c.b, got, c.want)
		}
	}
	if Diff(res("{}"), Response{500, h, []byte("{}")}, r) == "" || Diff(res("{}"), Response{200, nil, []byte("{}")}, r) == "" {
		t.Error("status or header change missed")
	}
	if d := Diff(res(`{"email":"a@b.c"}`), res(`{"email":"d@e.f"}`), r); strings.Contains(d, "@") {
		t.Errorf("leaks values: %s", d)
	}
}

func TestForm(t *testing.T) {
	r := Rules{FormFields: []string{"v", "list.*.at"}}
	for _, c := range []struct{ a, b, want string }{
		{`"2026-12-30T09:39:27.133Z"`, `"2026-12-30T09:39:28.001Z"`, ""},
		{`"2026-12-30T09:39:27.130Z"`, `"2026-12-30T09:39:28.13Z"`, "another format"},       // Go drops trailing zeros
		{`"2026-12-30T09:39:27.133Z"`, `"2026-12-30T09:39:27.133+00:00"`, "another format"}, // same moment, other text
		{`"2026-12-30T09:39:27.133Z"`, `"2026-12-30T15:09:27.133Z"`, "off by more"},         // local time sent as UTC
		{`"2026-12-30"`, `"2026-12-31"`, ""},
		{`1798623567133`, `1798623568133`, ""},
		{`1798623567133`, `1798623568`, "another format"}, // milliseconds became seconds
		{`7`, `12`, ""},
		{`7`, `"7"`, "another format"},
		{`7`, `7.5`, "another format"},
		{`"x"`, `null`, "another format"},
		{`"9b2f0c1e-3a4b-4c5d-8e6f-7a8b9c0d1e2f"`, `"0b2f0c1e-3a4b-4c5d-8e6f-7a8b9c0d1e2f"`, ""},
		{`"9b2f0c1e-3a4b-4c5d-8e6f-7a8b9c0d1e2f"`, `"0b2f0c1e-3a4b-7c5d-8e6f-7a8b9c0d1e2f"`, "another format"},
		{`"deadbeef01"`, `"DEADBEEF01"`, "another format"},
		{`"deadbeef01"`, `"deadbeef0102"`, "another format"},
	} {
		got := Diff(Response{Body: []byte(`{"v":` + c.a + `}`)}, Response{Body: []byte(`{"v":` + c.b + `}`)}, r)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s vs %s: got %q, want %q", c.a, c.b, got, c.want)
		}
	}
	list := func(b string) Response { return Response{Body: []byte(b)} }
	if d := Diff(list(`{"list":[{"at":1,"n":1}]}`), list(`{"list":[{"at":2,"n":2}]}`), r); d != "list.0.n differs" {
		t.Errorf("got %q", d)
	}
	if d := Diff(list(`{"v":"secret-1"}`), list(`{"v":"secret-other"}`), r); d == "" || strings.Contains(d, "secret") {
		t.Errorf("leaks values: %q", d)
	}
}

func TestLater(t *testing.T) {
	a, _ := Parse([]byte(`"2026-12-30T09:00:00.000Z"`))
	b, _ := Parse([]byte(`"2026-12-30T12:00:01.000Z"`))
	form := [][]string{{}}
	if d := Values(a, b, Fields{Form: form, Later: 3 * time.Hour}); len(d) != 0 {
		t.Error(d)
	}
	if d := Values(a, b, Fields{Form: form}); len(d) != 1 {
		t.Error("a time three hours off was accepted")
	}
}

func TestKinds(t *testing.T) {
	res := func(body string) Response { return Response{Status: 200, Body: []byte(body)} }
	for _, c := range []struct {
		a, b string
		want []string
	}{
		{`{"a":1}`, `{"a":1}`, nil},
		{`{"items":[{"price":1},{"price":2},{"price":3}]}`, `{"items":[{"price":9},{"price":8},{"price":7}]}`, []string{"items.*.price differs"}},
		{`{"by":{"sam@example.com":1,"x20261231":2}}`, `{"by":{}}`, []string{"by.* is missing"}},
		{`{"a":1,"b":1,"c":1,"d":1,"e":1,"f":1}`, `{}`, []string{"a is missing", "b is missing", "c is missing", "d is missing", "e is missing"}},
		{`[1]`, `[1,2]`, []string{"body has another length or type"}},
		{`x`, `y`, []string{"body differs"}},
	} {
		if got := Kinds(res(c.a), res(c.b), Rules{}); !slices.Equal(got, c.want) {
			t.Errorf("%s and %s: %q, want %q", c.a, c.b, got, c.want)
		}
	}
	if got := Kinds(Response{Status: 200}, Response{Status: 500}, Rules{}); !slices.Equal(got, []string{"status 200 became 500"}) {
		t.Error(got)
	}
}
