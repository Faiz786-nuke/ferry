// Written by Ferry. It repeats made-up requests, and expects the answers that
// the old service gave.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
)

var ferryRef = regexp.MustCompile(`\{\{(\d+)\.body\.([^{}]+)\}\}`)

func TestLikeTheOldService(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to an empty database")
	}
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	schema, err := os.ReadFile("testdata/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), string(schema)); err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Method, Path, Body string
		Header, Headers    map[string]string
		Status             int
		Answer             any
		Changing           []string
	}
	b, err := os.ReadFile("testdata/ferry.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&app{db: db}).routes())
	defer srv.Close()
	client := srv.Client().Transport // a client would refuse some redirects, even without following them

	var answers []any
	fill := func(s string) string {
		return ferryRef.ReplaceAllStringFunc(s, func(m string) string {
			p := ferryRef.FindStringSubmatch(m)
			n, _ := strconv.Atoi(p[1])
			if v := ferryAt(answers[n-1], strings.Split(p[2], ".")); v != nil {
				if f, ok := v.(float64); ok {
					return strconv.FormatFloat(f, 'f', -1, 64)
				}
				return fmt.Sprint(v)
			}
			return m
		})
	}
	for i, c := range cases {
		r, err := http.NewRequestWithContext(t.Context(), c.Method, srv.URL+fill(c.Path), strings.NewReader(fill(c.Body)))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range c.Header {
			r.Header.Set(k, fill(v))
		}
		res, err := client.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		var got any
		if json.Unmarshal(b, &got) != nil {
			got = string(b)
			if len(b) == 0 && c.Answer == nil {
				got = nil
			}
		}
		var whole any // later requests use values that are blanked below
		if json.Unmarshal(b, &whole) != nil {
			whole = got
		}
		answers = append(answers, whole)
		for _, p := range c.Changing {
			path := strings.Split(p, ".")[1:]
			if len(path) == 0 {
				got, c.Answer = nil, nil
				continue
			}
			ferryBlank(got, path)
			ferryBlank(c.Answer, path)
		}
		name := fmt.Sprintf("%d %s %.80s", i+1, c.Method, c.Path)
		if res.StatusCode != c.Status || !reflect.DeepEqual(got, c.Answer) {
			t.Errorf("%s:\n got %d %.500v\nwant %d %.500v", name, res.StatusCode, got, c.Status, c.Answer)
		}
		for k, v := range c.Headers {
			if g := ferryText(strings.Join(res.Header.Values(k), "\n")); g != v {
				t.Errorf("%s: header %s is %q, want %q", name, k, g, v)
			}
		}
	}
}

// ferryText reads a header that isn't UTF-8 as Latin-1, which Node.js writes.
func ferryText(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	r := make([]rune, len(s))
	for i := range len(s) {
		r[i] = rune(s[i])
	}
	return string(r)
}

func ferryAt(v any, path []string) any {
	for _, k := range path {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i >= len(x) {
				return nil
			}
			v = x[i]
		default:
			return nil
		}
	}
	return v
}

// ferryBlank replaces a value that changes by itself with the name of its type.
func ferryBlank(v any, path []string) {
	parent, k := ferryAt(v, path[:len(path)-1]), path[len(path)-1]
	switch x := parent.(type) {
	case map[string]any:
		if e, ok := x[k]; ok {
			x[k] = fmt.Sprintf("%T", e)
		}
	case []any:
		if i, err := strconv.Atoi(k); err == nil && i < len(x) {
			x[i] = fmt.Sprintf("%T", x[i])
		}
	}
}
