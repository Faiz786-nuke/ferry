package httpapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"ferry/internal/auth"
	"ferry/internal/migration"
	"ferry/internal/ops"
)

const root = "../../"

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(root + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// jsonNames lists the names of all settings, such as "canary.steps".
func jsonNames(typ reflect.Type, prefix string) (out []string) {
	for f := range typ.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct {
			out = append(out, jsonNames(ft, prefix+name+".")...)
		} else {
			out = append(out, prefix+name)
		}
	}
	return out
}

// TestGuideIsComplete fails when something is added to Ferry, but not to its guide.
func TestGuideIsComplete(t *testing.T) {
	guide := read(t, "docs/guide.md")
	needs := func(kind string, names ...string) {
		for _, n := range names {
			if !strings.Contains(guide, n) {
				t.Errorf("docs/guide.md doesn't mention the %s %s", kind, n)
			}
		}
	}
	quoted := func(s string) string { return "`" + s + "`" }

	for _, n := range append(jsonNames(reflect.TypeFor[migration.Spec](), ""), jsonNames(reflect.TypeFor[migration.Route](), "")...) {
		needs("setting", quoted(n))
	}
	for _, p := range migration.Phases {
		if p != migration.RollingBack { // a moment between two others
			needs("phase", quoted(string(p)))
		}
	}
	for _, a := range ops.Order {
		needs("action", quoted(string(a)), "| "+actionText[a].Label)
	}
	for _, r := range []auth.Role{auth.Viewer, auth.Operator, auth.Approver, auth.Admin, auth.Proxy} {
		needs("role", quoted(string(r)))
	}
	for _, rt := range (&Server{}).Routes() {
		path := strings.TrimPrefix(rt.Path, "/v1/projects/{project}")
		if rt.Page || path == rt.Path || rt.Perm == auth.RunProxy {
			continue
		}
		for from, to := range map[string]string{"{id}": "ID", "{request}": "REQUEST", "{proxy}": "PROXY", "{token}": "ID"} {
			path = strings.ReplaceAll(path, from, to)
		}
		if !regexp.MustCompile("(?m)^\\| `" + rt.Method + "[`, A-Z]* " + regexp.QuoteMeta(path) + "`|^\\| `GET`, `" + rt.Method + " " + regexp.QuoteMeta(path) + "`").MatchString(guide) {
			t.Errorf("docs/guide.md doesn't list %s %s", rt.Method, path)
		}
	}

	code := regexp.MustCompile(`Code: "([a-z_]+)"`)
	variable := regexp.MustCompile(`"(FERRY_[A-Z_]*[A-Z])"`)
	command := regexp.MustCompile(`(?m)^  ([a-z]+) .* {2,}[a-z]`)
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() && slices.Contains([]string{"node_modules", "test", "examples", ".git"}, d.Name()) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src := read(t, strings.TrimPrefix(path, root))
		for _, m := range code.FindAllStringSubmatch(src, -1) {
			if m[1] != "sign_in_failed" { // only shown on a page
				needs("error", quoted(m[1]))
			}
		}
		for _, m := range variable.FindAllStringSubmatch(src, -1) {
			if !strings.HasPrefix(m[1], "FERRY_TEST_") && m[1] != "FERRY_CHANGE" {
				needs("variable", m[1])
			}
		}
		if strings.HasSuffix(path, "cmd/ferry/main.go") {
			for _, m := range command.FindAllStringSubmatch(src, -1) {
				needs("command", "`ferry "+m[1])
			}
		}
		return nil
	})
}

// TestGuideExamplesWork checks what people copy: settings, links and pictures.
func TestGuideExamplesWork(t *testing.T) {
	guide := read(t, "docs/guide.md")
	checked := 0
	for _, m := range regexp.MustCompile("(?s)```json\n(.*?)```").FindAllStringSubmatch(guide, -1) {
		if !strings.Contains(m[1], `"routes"`) {
			continue
		}
		var spec migration.Spec
		d := json.NewDecoder(strings.NewReader(m[1]))
		d.DisallowUnknownFields()
		if err := d.Decode(&spec); err != nil {
			t.Errorf("an example of settings doesn't work: %v", err)
		}
		if spec.Legacy.URL == "" { // only shows a part
			spec.Legacy.URL, spec.Candidate.URL = "http://old", "http://new"
		}
		if err := spec.WithDefaults().Validate(); err != nil {
			t.Errorf("an example of settings is refused: %v", err)
		}
		checked++
	}
	if checked != 2 {
		t.Errorf("checked %d examples of settings, not 2", checked)
	}

	heading := regexp.MustCompile(`(?m)^#+ (.+)$`)
	id := regexp.MustCompile(`<a id="([^"]+)">`)
	drop := regexp.MustCompile(`<[^>]*>|[^\p{L}\p{N} _-]`)
	anchors := func(doc string) (out []string) {
		for _, m := range heading.FindAllStringSubmatch(doc, -1) {
			out = append(out, strings.ReplaceAll(strings.ToLower(drop.ReplaceAllString(m[1], "")), " ", "-"))
		}
		for _, m := range id.FindAllStringSubmatch(doc, -1) {
			out = append(out, m[1])
		}
		return out
	}
	link := regexp.MustCompile(`\]\(([^)]+)\)|src="([^"]+)"`)
	docs, _ := filepath.Glob(root + "docs/*.md")
	more, _ := filepath.Glob(root + "docs/*/*.md")
	for _, doc := range append(append(docs, more...), root+"README.md") {
		b, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range link.FindAllStringSubmatch(string(b), -1) {
			file, anchor, _ := strings.Cut(m[1]+m[2], "#")
			if strings.Contains(file, "://") {
				continue
			}
			target := doc
			if file != "" {
				target = filepath.Join(filepath.Dir(doc), file)
			}
			if _, err := os.Stat(target); err != nil {
				t.Errorf("%s links to %s, which doesn't exist", doc, file)
			} else if anchor != "" && strings.HasSuffix(target, ".md") {
				to, _ := os.ReadFile(target)
				if !slices.Contains(anchors(string(to)), anchor) {
					t.Errorf("%s links to %s#%s, which doesn't exist", doc, file, anchor)
				}
			}
		}
	}
}
