package replay

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"ferry/internal/migration"
)

func TestRecordThenReplay(t *testing.T) {
	file := t.TempDir() + "/r.jsonl"
	rec, err := NewRecorder(file, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"n":1}`, `{"n":2}`} {
		r := httptest.NewRequest("POST", "/things?x=1", nil)
		r.Header.Set("Authorization", "Bearer private")
		r.Header.Set("Cookie", "session=private")
		r.Header.Set("Content-Type", "application/json")
		rec.Record(r, []byte(body))
	}
	_ = rec.Close()
	raw, _ := os.ReadFile(file)
	if strings.Contains(string(raw), "private") {
		t.Fatal("credentials were recorded")
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Fatal("recording is readable by others")
	}
	echo := func(change string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			out := strings.Replace(string(b), change, "9", 1)
			_, _ = io.WriteString(w, strings.TrimSuffix(out, "}")+`,"q":"`+r.URL.RawQuery+`"}`)
		}))
		t.Cleanup(s.Close)
		return s
	}
	good, bad := echo("none"), echo("2")
	run := func(candidate string, routes []migration.Route) Report {
		f, _ := os.Open(file)
		defer f.Close()
		rep, err := Run(context.Background(), f, good.URL, candidate, routes, nil)
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	if r := run(good.URL, nil); r.Requests != 2 || r.Different != 0 {
		t.Fatalf("%+v", r)
	}
	if r := run(bad.URL, nil); r.Different != 1 || !strings.Contains(r.Differences[0], "request 2, POST /things?x=1: n differs") {
		t.Fatalf("%+v", r)
	}
	if r := run(bad.URL, []migration.Route{{Method: "POST", Path: "/things", IgnoreFields: []string{"n"}}}); r.Different != 0 {
		t.Fatalf("%+v", r)
	}
	if r := run("http://127.0.0.1:1", nil); r.Different != 2 {
		t.Fatalf("%+v", r)
	}
}

func TestReplayReadsOddRedirects(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "a\tb")
		w.WriteHeader(http.StatusFound)
	}))
	defer s.Close()
	rep, err := Run(context.Background(), strings.NewReader(`{"method":"GET","path":"/"}`), s.URL, s.URL, nil, nil)
	if err != nil || rep.Requests != 1 || rep.Different != 0 {
		t.Errorf("got %+v, %v", rep, err)
	}
}
