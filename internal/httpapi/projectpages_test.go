package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"ferry/internal/auth"
	"ferry/internal/migration"
	"ferry/internal/store"
)

// form sends what a browser sends for a form.
func (e *env) form(path, tok string, v url.Values) (int, string) {
	e.t.Helper()
	r, _ := http.NewRequest("POST", e.URL+path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Authorization", "Bearer "+tok)
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestDifferencesAPI(t *testing.T) {
	e := setup(t, nil)
	m := e.migration()
	proxy, viewer := e.token(auth.Proxy, "o@example.com"), e.token(auth.Viewer, "v@example.com")
	none := store.SideCounts{Hist: make([]int64, len(store.Buckets)+1)}
	route := m.Spec.Routes[0].Method + " " + m.Spec.Routes[0].Path
	send := func(edit func(*store.Comparison)) (int, string) {
		a := store.Comparison{Route: route, Compared: 10, Mismatched: 3, Kinds: map[string]int64{"<b>x</b> differs": 3}}
		if edit != nil {
			edit(&a)
		}
		b, _ := json.Marshal(store.Report{ProxyID: "p", Seq: time.Now().UnixNano(), ConfigVersion: m.Version, Legacy: none, Candidate: none, Compared: 10, Mismatched: 3, Answers: []store.Comparison{a}})
		return e.req("POST", "/v1/projects/"+e.project.ID+"/proxy/report?migration="+m.ID, proxy, string(b))
	}
	if code, body := send(nil); code != 204 {
		t.Fatal(code, body)
	}
	for name, edit := range map[string]func(*store.Comparison){
		"unknown route":       func(a *store.Comparison) { a.Route = "GET /secret" },
		"nothing compared":    func(a *store.Comparison) { a.Compared = 0 },
		"more than compared":  func(a *store.Comparison) { a.Mismatched = 11 },
		"more than differed":  func(a *store.Comparison) { a.Kinds["y"] = 4 },
		"negative":            func(a *store.Comparison) { a.Kinds["y"] = -1 },
		"a very long text":    func(a *store.Comparison) { a.Kinds[strings.Repeat("y", 2000)] = 1 },
		"a zero byte":         func(a *store.Comparison) { a.Kinds["y\x00"] = 1 },
		"an empty difference": func(a *store.Comparison) { a.Kinds[""] = 1 },
	} {
		if code, body := send(edit); code != 400 {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	code, body := e.req("GET", "/v1/projects/"+e.project.ID+"/migrations/"+m.ID+"/differences", viewer, "")
	var d Differences
	if err := json.Unmarshal([]byte(body), &d); code != 200 || err != nil || d.Compared != 10 || d.Mismatched != 3 || len(d.Routes) != 1 || d.Routes[0].Differences[0].Answers != 3 {
		t.Fatalf("%d %v %s", code, err, body)
	}
	if s := d.Text(); !strings.Contains(s, "3 of 10 answers differ") || !strings.Contains(s, "3  <b>x</b> differs") {
		t.Error(s)
	}
	if code, body = e.req("GET", "/p/"+e.project.ID+"/m/"+m.ID+"/differences", viewer, ""); code != 200 || strings.Contains(body, "<b>x") || !strings.Contains(body, "&lt;b&gt;x") {
		t.Fatal(code, body)
	}
}

func TestDifferencesHeadline(t *testing.T) {
	for _, c := range []struct {
		d           Differences
		title, tone string
	}{
		{Differences{Phase: migration.Draft}, "No answers compared yet", "idle"},
		{Differences{Compared: 5}, "All answers match", "good"},
		{Differences{Compared: 1000, Mismatched: 1}, "1 of 1,000 answers differ", "error"},
		{Differences{Compared: 1000, Mismatched: 1, Limit: .01}, "1 of 1,000 answers differ", "warn"},
	} {
		if title, _, tone := c.d.Headline(); title != c.title || tone != c.tone {
			t.Errorf("%+v: %q %s", c.d, title, tone)
		}
	}
	if s := printable("a\x1b[31m differs"); s != "a?[31m differs" {
		t.Error(s)
	}
}

func TestDescribe(t *testing.T) {
	for _, c := range [][3]string{
		{"member.set", `{"email":"a@b.c","role":"viewer"}`, "a@b.c is now viewer"},
		{"member.set", `{"email":"a@b.c","role":""}`, "a@b.c removed"},
		{"token.created", `{"id":"1","name":"cli","role":"admin"}`, "Token cli created, with the role admin"},
		{"proxy.forgotten", `{"proxy":"p1"}`, "Proxy p1 forgotten"},
		{"user.pause", `{"from":"canary","to":"canary","reason":"lunch"}`, "pause: lunch"},
		{"auto.rolled_back", `{"from":"canary","to":"rolled_back","reason":"too slow"}`, "Shifting traffic to Rolled back: too slow"},
	} {
		if what, icon, tone := describe(store.Event{Action: c[0], Detail: json.RawMessage(c[1])}); what != c[2] || icon == "" || tone == "" {
			t.Errorf("%s: %q %s %s", c[0], what, icon, tone)
		}
	}
}

// Whoever looks at a requested switch learns who has to act, and only people
// who can operate the project see the addresses of others.
func TestApprovalMessage(t *testing.T) {
	e := setup(t, nil)
	m := e.migration()
	change := func(apply func(*migration.Migration)) {
		t.Helper()
		if _, err := e.st.Mutate(ctx, store.Change{ID: m.ID, Actor: "t", Action: "t", Apply: func(x *migration.Migration) error { apply(x); return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	member := func(email string, r auth.Role) {
		t.Helper()
		if err := e.st.SetMember(ctx, e.project.ID, email, r, "t"); err != nil {
			t.Fatal(err)
		}
	}
	sees := func(who string, r auth.Role, want string, not ...string) {
		t.Helper()
		code, body := e.req("GET", "/p/"+e.project.ID+"/m/"+m.ID, e.token(r, who), "")
		_, note, ok := strings.Cut(body, `<div id="approval" data-live>`)
		if note, _, _ = strings.Cut(note, `<div class="crossing">`); code != 200 || !ok {
			t.Fatal(code, body)
		}
		if want == "" && strings.Contains(note, "requested the database switch") || !strings.Contains(note, want) {
			t.Errorf("%s %s: want %q in %s", r, who, want, note)
		}
		for _, n := range not {
			if strings.Contains(note, n) {
				t.Errorf("%s %s: %q in %s", r, who, n, note)
			}
		}
	}
	const boss, robin = "admin@example.com", "robin@example.com"
	for _, ph := range []migration.Phase{migration.ShadowPhase, migration.CanaryPhase, migration.Replicating, migration.Verifying, migration.Ready} {
		change(func(x *migration.Migration) { x.Phase = ph })
	}
	sees(boss, auth.Admin, "") // nobody has requested it yet
	change(func(x *migration.Migration) { x.RequestedBy = boss })
	sees(boss, auth.Admin, "Add someone</a>", boss)
	sees(boss, auth.Approver, "Ask a project admin", "/people")

	member("olga@example.com", auth.Operator)
	member(robin, auth.Approver)
	sees(boss, auth.Admin, "You requested the database switch", "olga@", "Nobody else")
	sees(boss, auth.Admin, "<li>"+robin+"</li>")
	sees(robin, auth.Approver, boss+" requested the database switch, and you can approve it", "Someone else")
	sees("olga@example.com", auth.Operator, "<li>"+robin+"</li>", "you can approve", "<li>"+boss)
	sees("vic@example.com", auth.Viewer, "An approver or admin has to approve it", robin, "Nobody else")

	for _, n := range []string{"s1", "s2", "s3"} {
		member(n+"@example.com", auth.Approver)
	}
	sees(boss, auth.Admin, "<li>and 1 more</li>", "s3@")
	change(func(x *migration.Migration) { x.Paused = true })
	sees(boss, auth.Admin, "")
	change(func(x *migration.Migration) { x.Paused, x.Phase = false, migration.Cutover })
	sees(boss, auth.Admin, "")
}

func TestPeoplePage(t *testing.T) {
	e := setup(t, nil)
	path := "/p/" + e.project.ID + "/people"
	admin := e.token(auth.Admin, "o@example.com")
	for _, r := range []auth.Role{auth.Viewer, auth.Operator, auth.Approver} {
		tok := e.token(r, "x@example.com")
		if code, _ := e.req("GET", path, tok, ""); code != 403 {
			t.Errorf("%s sees the page: %d", r, code)
		}
		if code, _ := e.req("POST", path, tok, "do=set&email=x@example.com&role=admin"); code != 403 {
			t.Errorf("%s can become an admin: %d", r, code)
		}
	}
	form := func(v url.Values) (int, string) { return e.form(path, admin, v) }
	for name, c := range map[string]struct {
		v    url.Values
		code int
		want string
	}{
		"a bad address":   {url.Values{"do": {"set"}, "email": {"x"}, "role": {"viewer"}}, 422, "is not a valid address"},
		"no role":         {url.Values{"do": {"set"}, "email": {"new@example.com"}}, 422, "The role is missing"},
		"the proxy role":  {url.Values{"do": {"set"}, "email": {"new@example.com"}, "role": {"proxy"}}, 422, "The role must be"},
		"a bad token":     {url.Values{"do": {"token"}, "name": {"A b"}, "role": {"viewer"}, "days": {"9999"}}, 422, "between 1 and 365"},
		"unknown":         {url.Values{"do": {"x"}}, 400, "unknown"},
		"another's token": {url.Values{"do": {"revoke"}, "token": {e.project.ID}}, 404, "Not found"},
	} {
		if code, body := form(c.v); code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d, %v", name, code, strings.Contains(body, c.want))
		}
	}
	if code, body := form(url.Values{"do": {"token"}, "name": {"cli"}, "role": {"viewer"}, "days": {"3"}}); code != 200 || !strings.Contains(body, "Copy the new token now") {
		t.Fatal(code)
	}
}
