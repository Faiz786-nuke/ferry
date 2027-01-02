package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ferry/internal/auth"
	"ferry/internal/httpx"
	"ferry/internal/migration"
	"ferry/internal/oidctest"
	"ferry/internal/store"
	"ferry/internal/testpg"
)

var ctx = context.Background()

type env struct {
	*httptest.Server
	t       *testing.T
	st      *store.Store
	db      testpg.DB
	project store.Project
	srv     *Server
	logs    *bytes.Buffer
}

func setup(t *testing.T, edit func(*Config)) *env {
	t.Helper()
	t.Parallel()
	db := testpg.Old.Create(t)
	st, err := store.Open(ctx, db.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject(ctx, "demo", "admin@example.com", "test")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, db: db, project: p, logs: &bytes.Buffer{}}
	cfg := Config{Store: st, UpstreamAllow: []string{"*:80"}, BaseURL: "http://localhost", IPRate: 1e4, CallerRate: 1e4,
		Log: slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{ReplaceAttr: httpx.Redact}))}
	if edit != nil {
		edit(&cfg)
	}
	e.srv = New(cfg)
	e.Server = httptest.NewServer(e.srv.Handler())
	t.Cleanup(e.Close)
	return e
}

func (e *env) token(role auth.Role, owner string) string {
	e.t.Helper()
	tok, _, err := e.st.CreateToken(ctx, e.project.ID, string(role), role, time.Hour, owner, "test")
	if err != nil {
		e.t.Fatal(err)
	}
	return tok
}

func (e *env) req(method, path, tok, body string) (int, string) {
	e.t.Helper()
	r, _ := http.NewRequest(method, e.URL+path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

const spec = `{"legacy":{"url":"http://old"},"candidate":{"url":"http://new"},"routes":[{"method":"GET","path":"/","read_only":true}]}`

func (e *env) migration() migration.Migration {
	e.t.Helper()
	var sp migration.Spec
	_ = json.Unmarshal([]byte(spec), &sp)
	m, err := e.st.CreateMigration(ctx, e.project.ID, "orders", sp.WithDefaults(), "test")
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

// Every role is tried against every endpoint, including ones added later.
func TestRoleMatrix(t *testing.T) {
	e := setup(t, nil)
	m := e.migration()
	other, err := e.st.CreateProject(ctx, "other", "x@example.com", "test")
	if err != nil {
		t.Fatal(err)
	}
	forged, _ := auth.NewToken()
	fill := func(path, project string) string {
		return strings.NewReplacer("{project}", project, "{id}", m.ID, "{token}", m.ID, "{proxy}", "p", "{request}", "request-1", "{$}", "").Replace(path)
	}
	for _, role := range []auth.Role{auth.Viewer, auth.Operator, auth.Approver, auth.Admin, auth.Proxy} {
		tok := e.token(role, "o@example.com")
		for _, rt := range e.srv.Routes() {
			name := string(role) + " " + rt.Method + " " + rt.Path
			q := ""
			if strings.HasSuffix(rt.Path, "/proxy/config") {
				q = "?migration=" + m.ID
			}
			got, _ := e.req(rt.Method, fill(rt.Path, e.project.ID)+q, tok, "")
			if allowed := rt.Perm == "" || role.Can(rt.Perm); allowed == (got == 403) || got == 401 || got >= 500 {
				t.Errorf("%s: allowed=%v but got %d", name, allowed, got)
			}
			if rt.Perm == "" {
				continue
			}
			if got, _ := e.req(rt.Method, fill(rt.Path, other.ID), tok, ""); got != 404 {
				t.Errorf("%s in another project: got %d, want 404", name, got)
			}
		}
	}
	for _, rt := range e.srv.Routes() {
		for _, tok := range []string{"", forged, "junk"} {
			got, _ := e.req(rt.Method, fill(rt.Path, e.project.ID), tok, "")
			if want := map[bool]int{true: 303, false: 401}[rt.Page]; got != want {
				t.Errorf("%s %s without a valid token: got %d", rt.Method, rt.Path, got)
			}
		}
	}
}

func TestCannotReachAnotherProjectsMigration(t *testing.T) {
	e := setup(t, nil)
	other, _ := e.st.CreateProject(ctx, "other", "x@example.com", "test")
	foreign, err := e.st.CreateMigration(ctx, other.ID, "secret", migration.Spec{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	tok := e.token(auth.Admin, "a@example.com")
	base := "/v1/projects/" + e.project.ID + "/migrations/" + foreign.ID
	for _, c := range [][3]string{{"GET", "", ""}, {"GET", "/status", ""}, {"GET", "/decisions", ""}, {"GET", "/performance", ""}, {"GET", "/differences", ""}, {"GET", "/requests", ""}, {"GET", "/requests/request-1", ""}, {"GET", "/code", ""}, {"PUT", "/code", `{}`}, {"POST", "/actions", `{"action":"start","version":1}`},
		{"PUT", "", `{"version":1,"spec":` + spec + `}`}, {"DELETE", "/proxies/p", ""}} {
		if got, body := e.req(c[0], base+c[1], tok, c[2]); got != 404 {
			t.Errorf("%s %s: %d %s", c[0], c[1], got, body)
		}
	}
	if _, body := e.req("GET", base+"/events", tok, ""); strings.Contains(body, "created") {
		t.Error("events of another project are visible")
	}
}

func TestInputIsStrict(t *testing.T) {
	e := setup(t, nil)
	tok := e.token(auth.Operator, "o@example.com")
	path := "/v1/projects/" + e.project.ID + "/migrations"
	for body, want := range map[string]int{
		`{`: 400, `{"name":"a","extra":1}`: 400, `{"name":"a"} {}`: 400, `[]`: 400,
		`{"name":"a","spec":{}}`:             422,
		`{"name":"A b","spec":` + spec + `}`: 422,
		`{"name":"a","spec":` + strings.Replace(spec, "http://old", "http://169.254.169.254", 1) + `}`: 422,
		`{"name":"a","spec":` + strings.Replace(spec, "http://old", "http://old:22", 1) + `}`:          422,
		`{"name":"` + strings.Repeat("a", maxBody) + `"}`:                                              413,
		`{"name":"a","spec":` + spec + `}`:                                                             201,
	} {
		got, res := e.req("POST", path, tok, body)
		if got != want {
			t.Errorf("%.60s: got %d, want %d: %.200s", body, got, want, res)
		}
		if got >= 400 && !strings.Contains(res, `"request_id"`) {
			t.Errorf("not a problem response: %.200s", res)
		}
		if got == 422 && !strings.Contains(res, `"fields":[{"field":"`) {
			t.Errorf("doesn't name the field: %.300s", res)
		}
	}
	r, _ := http.NewRequest("POST", e.URL+path, strings.NewReader("name=a"))
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if res, _ := http.DefaultClient.Do(r); res.StatusCode != 415 {
		t.Errorf("form body accepted: %d", res.StatusCode)
	}
}

func FuzzDecodeSpec(f *testing.F) {
	f.Add(spec)
	f.Add(`{"canary":{"steps":[1,100]},"observe":"1h"}`)
	f.Fuzz(func(t *testing.T, in string) {
		var s migration.Spec
		if decodeStrict(json.NewDecoder(strings.NewReader(in)), &s) != nil {
			return
		}
		s = s.WithDefaults()
		if s.Validate() != nil {
			return
		}
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var again migration.Spec
		if err := json.Unmarshal(b, &again); err != nil || again.Validate() != nil {
			t.Fatalf("a valid spec did not survive a round trip: %s", b)
		}
	})
}

func TestRateLimit(t *testing.T) {
	e := setup(t, func(c *Config) { c.CallerRate = 2 })
	tok, other := e.token(auth.Viewer, "o@example.com"), e.token(auth.Admin, "o@example.com")
	limited := 0
	for range 20 {
		if got, _ := e.req("GET", "/v1/projects", tok, ""); got == 429 {
			limited++
		}
	}
	if limited < 14 {
		t.Fatalf("only %d of 20 requests were limited", limited)
	}
	if got, _ := e.req("GET", "/v1/projects", other, ""); got != 200 {
		t.Fatal("one caller's limit affected another")
	}
	r, _ := http.NewRequest("GET", e.URL+"/v1/projects", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	if res, _ := http.DefaultClient.Do(r); res.Header.Get("Retry-After") == "" {
		t.Fatal("no Retry-After header")
	}
}

func TestInternalErrorsAreHidden(t *testing.T) {
	e := setup(t, nil)
	w := httptest.NewRecorder()
	e.srv.fail(w, httpx.WithRequestID(httptest.NewRequest("GET", "/", nil)), true, errors.New("dial postgres://bob:hunter2@db: refused"))
	if w.Code != 500 || strings.Contains(w.Body.String(), "postgres") {
		t.Fatal(w.Body.String())
	}
	if strings.Contains(e.logs.String(), "hunter2") || !strings.Contains(e.logs.String(), "refused") {
		t.Fatal(e.logs.String())
	}
}

func TestLogsHaveRouteNotSecrets(t *testing.T) {
	e := setup(t, nil)
	tok := e.token(auth.Viewer, "o@example.com")
	e.req("GET", "/v1/projects/"+e.project.ID+"/migrations?q=private", tok, "")
	out := e.logs.String()
	if !strings.Contains(out, `"route":"GET /v1/projects/{project}/migrations"`) || strings.Contains(out, tok) || strings.Contains(out, "private") {
		t.Fatal(out)
	}
}

func browser(t *testing.T) *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

func withOIDC(t *testing.T, p *oidctest.Provider) *env {
	e := setup(t, nil)
	o, err := NewOIDC(ctx, p.URL, "ferry", "x", e.URL)
	if err != nil {
		t.Fatal(err)
	}
	e.srv.OIDC = o
	e.Config.Handler = e.srv.Handler()
	return e
}

func page(t *testing.T, res *http.Response, err error) (int, string) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestBrowserSignInAndTwoPersonRule(t *testing.T) {
	p := oidctest.New()
	defer p.Close()
	e := withOIDC(t, p)
	b := browser(t)
	res, err := b.Post(e.URL+"/auth/start", "", nil)
	if code, body := page(t, res, err); code != 200 || !strings.Contains(body, "demo") {
		t.Fatalf("sign-in failed: %d %s", code, body)
	}
	m := e.migration()
	url := e.URL + "/p/" + e.project.ID + "/m/" + m.ID
	form := func(action, version string) (int, string) {
		res, err := b.Post(url+"/actions", "application/x-www-form-urlencoded", strings.NewReader("action="+action+"&version="+version))
		return page(t, res, err)
	}
	if code, body := form("start", "1"); code != 200 || !strings.Contains(body, "Comparing") {
		t.Fatalf("%d %s", code, body)
	}
	// Put it at the approval gate with this same person as the requester.
	for _, ph := range []migration.Phase{migration.CanaryPhase, migration.Replicating, migration.Verifying, migration.Ready} {
		if m, err = e.st.Mutate(ctx, store.Change{ID: m.ID, Actor: "t", Action: "t", Apply: func(x *migration.Migration) error { x.Phase = ph; return nil }}); err != nil {
			t.Fatal(err)
		}
	}
	tok := e.token(auth.Admin, "admin@example.com") // the same person's own token
	act := func(tok, action string) int {
		code, _ := e.req("POST", "/v1/projects/"+e.project.ID+"/migrations/"+m.ID+"/actions", tok, `{"action":"`+action+`","version":`+jsonInt(e, m.ID)+`}`)
		return code
	}
	if code := act(tok, "request_cutover"); code != 200 {
		t.Fatal(code)
	}
	if code, _ := form("approve_cutover", jsonInt(e, m.ID)); code != 409 {
		t.Fatalf("a person approved their own token's request: %d", code)
	}
	if code := act(e.token(auth.Operator, "b@example.com"), "approve_cutover"); code != 403 {
		t.Fatalf("an operator approved: %d", code)
	}
	if code := act(e.token(auth.Approver, "b@example.com"), "approve_cutover"); code != 200 {
		t.Fatal(code)
	}
	r, _ := http.NewRequest("POST", e.URL+"/logout", nil)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err = b.Do(r)
	if code, _ := page(t, res, err); code != 403 {
		t.Fatalf("cross-site request accepted: %d", code)
	}
	res, err = b.Post(e.URL+"/logout", "", nil)
	page(t, res, err)
	res, err = b.Get(url)
	if _, body := page(t, res, err); !strings.Contains(body, "Continue to sign in") {
		t.Fatal("still signed in after signing out")
	}
}

func jsonInt(e *env, id string) string {
	m, err := e.st.MigrationByID(ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	b, _ := json.Marshal(m.Version)
	return string(b)
}

func TestSignInRejectsBadIdentities(t *testing.T) {
	cases := map[string]func(*oidctest.Provider){
		"unverified email": func(p *oidctest.Provider) { p.Verified = false },
		"wrong key":        func(p *oidctest.Provider) { p.WrongKey = true },
		"expired":          func(p *oidctest.Provider) { p.Edit = func(c map[string]any) { c["exp"] = 1 } },
		"other audience":   func(p *oidctest.Provider) { p.Edit = func(c map[string]any) { c["aud"] = "x" } },
		"replayed nonce":   func(p *oidctest.Provider) { p.Edit = func(c map[string]any) { c["nonce"] = "x" } },
	}
	p := oidctest.New()
	defer p.Close()
	e := withOIDC(t, p)
	for name, edit := range cases {
		p.Verified, p.WrongKey, p.Edit = true, false, nil
		edit(p)
		b := browser(t)
		res, err := b.Post(e.URL+"/auth/start", "", nil)
		if code, _ := page(t, res, err); code != 400 {
			t.Errorf("%s: got %d", name, code)
		}
	}
	res, err := browser(t).Get(e.URL + "/auth/callback?code=c&state=x")
	if code, _ := page(t, res, err); code != 400 {
		t.Errorf("callback without a sign-in: got %d", code)
	}
}

func TestProxyConfigWaitsForChange(t *testing.T) {
	e := setup(t, nil)
	m := e.migration()
	tok := e.token(auth.Proxy, "o@example.com")
	path := "/v1/projects/" + e.project.ID + "/proxy/config?migration=" + m.ID + "&version="
	if code, body := e.req("GET", path+"0", tok, ""); code != 200 || !strings.Contains(body, `"weight":0`) {
		t.Fatal(code, body)
	}
	time.AfterFunc(200*time.Millisecond, func() {
		_, _ = e.st.Mutate(ctx, store.Change{ID: m.ID, Actor: "t", Action: "t", Apply: func(m *migration.Migration) error { m.Phase = migration.ShadowPhase; return nil }})
	})
	start := time.Now()
	_, body := e.req("GET", path+"1", tok, "")
	if d := time.Since(start); !strings.Contains(body, `"shadow"`) || d < 150*time.Millisecond || d > 2*time.Second {
		t.Fatalf("after %s: %s", d, body)
	}
}
