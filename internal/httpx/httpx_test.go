package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"ferry/internal/auth"
	"ferry/internal/trail"
)

func TestLogsNeverContainCredentials(t *testing.T) {
	tok, _ := auth.NewToken()
	var buf bytes.Buffer
	l := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{ReplaceAttr: Redact}))
	l.Error("x", "err", errors.New("connect postgres://bob:hunter2@db/x"), "note", "host=a password=hunter2 user=b",
		"Authorization", "hunter2", "source_dsn", "hunter2", "body", "Bearer "+tok)
	if out := buf.String(); strings.Contains(out, "hunter2") || strings.Contains(out, tok) {
		t.Fatal(out)
	}
}

// The quick checks must agree with the expressions they stand in for.
func FuzzRedact(f *testing.F) {
	for _, s := range []string{"", "x_token", "TOKE\u212a", "pa\u017fsword", "myDSN", "tok", "abcdefgh", "a b c d e f", "postgres://a:b@c/d", "PassWord='a b' x", "ferry_" + strings.Repeat("a", 43)} {
		f.Add(s)
	}
	id := regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	f.Fuzz(func(t *testing.T, s string) {
		if got, want := secretKey(s), secretKeyRe.MatchString(s); got != want {
			t.Errorf("key %q: %v, want %v", s, got, want)
		}
		want := ferryTokRe.ReplaceAllString(pwPairRe.ReplaceAllString(urlCredRe.ReplaceAllString(s, "://[redacted]@"), "${1}[redacted]"), "[redacted]")
		if got := Scrub(s); got != want {
			t.Errorf("%q became %q, want %q", s, got, want)
		}
		if got, want := trail.ValidID(s), id.MatchString(s); got != want {
			t.Errorf("request ID %q: %v, want %v", s, got, want)
		}
	})
}

func TestClientIPOnlyTrustsKnownBalancers(t *testing.T) {
	trusted, err := ParseTrusted("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ remote, xff, want string }{
		{"203.0.113.9:1", "1.1.1.1", "203.0.113.9"},             // direct callers can't lie
		{"10.0.0.1:1", "1.1.1.1", "1.1.1.1"},                    // believed
		{"10.0.0.1:1", "6.6.6.6, 1.1.1.1, 10.0.0.2", "1.1.1.1"}, // spoofed first entry ignored
		{"10.0.0.1:1", "", "10.0.0.1"}, {"10.0.0.1:1", "junk", "10.0.0.1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		r.Header.Set("X-Forwarded-For", c.xff)
		if got := trusted.ClientIP(r); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

func TestUpstreamAllowlist(t *testing.T) {
	allow := []string{"*.internal:8080", "api.example.com:443", "*:9000"}
	for raw, want := range map[string]bool{
		"http://a.internal:8080": true, "https://api.example.com": true, "http://API.example.com:443": true,
		"http://a.internal:22": false, "http://evil.com:8080": false, "http://a.internal.evil.com:8080": false,
		"http://169.254.169.254:9000": false, "http://[::ffff:169.254.169.254]:9000": false, "http://0.0.0.0:9000": false, "::": false,
	} {
		if got := AllowedUpstream(allow, raw); got != want {
			t.Errorf("%s: got %v", raw, got)
		}
	}
	if AllowedUpstream(nil, "http://a:1") {
		t.Error("an empty list must allow nothing")
	}
}

func TestDialerBlocksMetadataAddress(t *testing.T) {
	c, err := Dialer().Dial("tcp", net.JoinHostPort("169.254.169.254", "80"))
	if err == nil {
		c.Close()
	}
	if !errors.Is(err, ErrForbiddenAddress) {
		t.Fatalf("got %v", err)
	}
}

// TestLogLinesCantBeForged: paths come from users, and can hold line breaks.
func TestLogLinesCantBeForged(t *testing.T) {
	r := httptest.NewRequest("GET", "/orders%0D%0A%7B%22level%22:%22ERROR%22,%22msg%22:%22forged%22%7D%0A", nil)
	if !strings.Contains(r.URL.Path, "\r\n{\"level\":\"ERROR\"") {
		t.Fatalf("the path has no line break: %q", r.URL.Path)
	}
	var out bytes.Buffer
	slog.New(Handler(&out, slog.LevelInfo)).Info("request", "method", "GET\nX", "path", r.URL.Path)
	if n := strings.Count(out.String(), "\n"); n != 1 || strings.Contains(out.String(), "\r") {
		t.Errorf("one entry became %d lines: %s", n, out.String())
	}
	var line struct{ Level, Msg, Path string }
	if err := json.Unmarshal(out.Bytes(), &line); err != nil || line.Level != "INFO" || line.Msg != "request" || line.Path != r.URL.Path {
		t.Errorf("not the entry that was written: %+v, %v", line, err)
	}
}
