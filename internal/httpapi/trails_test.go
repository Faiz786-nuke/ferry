package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"ferry/internal/auth"
	"ferry/internal/codeview"
	"ferry/internal/trail"
)

func TestRequestsAPI(t *testing.T) {
	e := setup(t, nil)
	m := e.migration()
	route := m.Spec.Routes[0]
	proxy, viewer := e.token(auth.Proxy, "o@example.com"), e.token(auth.Viewer, "o@example.com")
	post := "/v1/projects/" + e.project.ID + "/proxy/requests?migration=" + m.ID
	base := "/v1/projects/" + e.project.ID + "/migrations/" + m.ID + "/requests"

	good := trail.Record{ID: "request-1", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", At: time.Now(), Method: route.Method, Route: route.Path, Status: 200, Service: "old_after_retry",
		Kept: trail.Retried, Version: m.Version, Why: trail.Share, Weight: 25, Position: 11, Took: 41_000,
		Tries: []trail.Try{{New: true, Took: 30_000, Status: 503, Failure: "status"}, {Start: 30_100, Took: 10_000, Status: 200}}}
	send := func(proxyID string, rs ...trail.Record) int {
		b, _ := json.Marshal(trail.Message{ProxyID: proxyID, Sent: time.Now(), Requests: rs})
		got, _ := e.req("POST", post, proxy, string(b))
		return got
	}
	for name, edit := range map[string]func(*trail.Record){
		"another route":  func(r *trail.Record) { r.Route = "/secret/path" },
		"future version": func(r *trail.Record) { r.Version = m.Version + 1 },
		"bad ID":         func(r *trail.Record) { r.ID = "<script>" },
		"bad reason":     func(r *trail.Record) { r.Kept = "x" },
		"long ago":       func(r *trail.Record) { r.At = time.Now().Add(-48 * time.Hour) },
	} {
		bad := good
		if edit(&bad); send("p1", bad) != 400 {
			t.Errorf("%s was accepted", name)
		}
	}
	if send("no/proxy", good) != 400 || send("p1") != 400 || send("p1", make([]trail.Record, trail.MaxMessage+1)...) != 400 {
		t.Error("an impossible message was accepted")
	}
	other := good
	other.ID, other.TraceID, other.Kept, other.Service = "request-2", "", trail.Slowest, "old"
	if got := send("p1", good, other); got != 204 {
		t.Fatalf("got %d", got)
	}

	var list Requests
	_, body := e.req("GET", base+"?kept=retried&kept=failed", viewer, "")
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list.Requests) != 1 || list.Requests[0].ID != good.ID || list.Counts[trail.Slowest] != 1 {
		t.Errorf("%v %s", err, body)
	}
	for _, id := range []string{good.ID, good.TraceID} {
		var one Trail
		got, body := e.req("GET", base+"/"+id, viewer, "")
		if err := json.Unmarshal([]byte(body), &one); err != nil || got != 200 || len(one.Requests) != 1 || one.Requests[0].Cause == nil || one.Requests[0].Explained == "" {
			t.Fatalf("%s: %d %v %s", id, got, err, body)
		}
		if text := one.Text(); !strings.Contains(text, "position 11") || !strings.Contains(text, "New service") || !strings.Contains(text, "Decided by "+one.Requests[0].Cause.Actor) {
			t.Errorf("%s", text)
		}
	}
	if got, body := e.req("GET", base+"/never-seen", viewer, ""); got != 404 || !strings.Contains(body, "not_kept") {
		t.Errorf("%d %s", got, body)
	}

	// Somebody's own change can be found by the ID of their API request.
	operator := e.token(auth.Operator, "o@example.com")
	e.req("POST", strings.TrimSuffix(base, "/requests")+"/actions", operator, fmt.Sprintf(`{"action":"start","version":%d}`, m.Version))
	events, err := e.st.Events(ctx, e.project.ID, m.ID, 0, 10)
	if err != nil || len(events) == 0 || !trail.ValidID(events[0].RequestID) {
		t.Fatalf("%v %+v", err, events)
	}
	if got, body := e.req("GET", base+"/"+events[0].RequestID, viewer, ""); got != 200 || !strings.Contains(body, events[0].Action) {
		t.Errorf("%d %s", got, body)
	}
	for path, want := range map[string]string{"": "GET", "?show=problems": good.ID, "/" + good.ID: "Why it went there"} {
		if got, body := e.req("GET", "/p/"+e.project.ID+"/m/"+m.ID+"/requests"+path, viewer, ""); got != 200 || !strings.Contains(body, want) {
			t.Errorf("page %s: %d", path, got)
		}
	}
	if got, _ := e.req("GET", "/p/"+e.project.ID+"/m/"+m.ID+"/requests?show=x", viewer, ""); got != 404 {
		t.Errorf("an unknown kind: %d", got)
	}
}

func TestCodeAPI(t *testing.T) {
	e := setup(t, nil)
	m := e.migration()
	viewer, operator := e.token(auth.Viewer, "o@example.com"), e.token(auth.Operator, "o@example.com")
	path, page := "/v1/projects/"+e.project.ID+"/migrations/"+m.ID+"/code", "/p/"+e.project.ID+"/m/"+m.ID+"/code"
	if got, _ := e.req("GET", path, viewer, ""); got != 404 {
		t.Errorf("no code yet: %d", got)
	}
	if got, body := e.req("GET", page, viewer, ""); got != 200 || !strings.Contains(body, "No code to compare yet") {
		t.Errorf("empty page: %d", got)
	}
	c := codeview.Comparison{Old: codeview.Service{Language: "JavaScript", Lines: 9}, New: codeview.Service{Language: "Go", Lines: 12}, Routes: []codeview.Route{{Name: "GET /a", Result: "proven", Tried: 3, Noticed: 3,
		Pair: codeview.Pair{Old: []codeview.Part{{File: "a.js", From: 4, Code: "const a = '</code><script>alert(1)</script>';"}}, New: []codeview.Part{{File: "a.go", From: 7, Code: strings.Repeat("x := 1\n", maxBody/5)}}}}}}
	b, _ := json.Marshal(c)
	if len(b) <= maxBody {
		t.Fatal("the test should be larger than other bodies can be")
	}
	if got, body := e.req("PUT", path, operator, string(b)); got != 204 {
		t.Fatalf("%d %.300s", got, body)
	}
	for _, bad := range []string{`{}`, `{"routes":1}`, strings.Replace(string(b), `"proven"`, `"great"`, 1)} {
		if got, _ := e.req("PUT", path, operator, bad); got != 400 {
			t.Errorf("%.30s: %d", bad, got)
		}
	}
	got, body := e.req("GET", page, viewer, "")
	if got != 200 || strings.Contains(body, "<script>alert") || !strings.Contains(body, "&lt;script&gt;alert") || !strings.Contains(body, `data-n="4"`) {
		t.Errorf("the code page is wrong: %d", got)
	}
	if es, _ := e.st.Events(ctx, e.project.ID, m.ID, 0, 1); len(es) != 1 || es[0].Action != "code.saved" {
		t.Errorf("not in the history: %+v", es)
	}
}
