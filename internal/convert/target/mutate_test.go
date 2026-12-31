package target

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"ferry/internal/convert/sandbox"
)

// The changed sample must build, with the compiler on this computer.
func TestChangesBuild(t *testing.T) {
	for sample, want := range map[string][]string{
		"orders": {"<= in place of <: quantity < 1", "leave out the condition: n <= 200", "one more than 200", `another text than "not found"`, "< in place of <=: n <= 200"},
		"shop":   {`leave out the condition: r <= '\r'`, "one more than 16384", "turn the condition around: err != nil"},
	} {
		t.Run(sample, func(t *testing.T) { changesBuild(t, "../../../examples/"+sample+"-converted", want) })
	}
}

func changesBuild(t *testing.T, sample string, wants []string) {
	files, err := Go.Read(sample)
	if err != nil {
		t.Fatal(err)
	}
	drop := map[int]bool{}
	for range 12 {
		out, all, spans, err := mutate(files, drop)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		for _, f := range out {
			p := filepath.Join(dir, f.Path)
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, f.Data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		c := exec.Command("go", "build", "-trimpath", "-gcflags=-e", "-o", filepath.Join(dir, "service"), ".")
		c.Dir = dir
		b, err := c.CombinedOutput()
		if err == nil {
			text := ""
			for _, x := range all {
				text += x.What + "\n"
			}
			for _, want := range wants {
				if !strings.Contains(text, want) {
					t.Errorf("no change %q in:\n%s", want, text)
				}
			}
			if len(drop) > len(all)/4 {
				t.Errorf("the compiler refused %d of %d changes", len(drop), len(all)+len(drop))
			}
			t.Logf("%d changes, %d refused by the compiler", len(all), len(drop))
			return
		}
		if drops(string(b), out, spans, drop) == 0 {
			t.Fatalf("%s\n%s", b, out)
		}
	}
	t.Fatal("still doesn't build")
}

func TestDropsFindTheCause(t *testing.T) {
	src := "package main\n\nvar a = [3]int{}\n\nfunc f(n int) bool { return n < 1 || n > 9 }\n"
	files, _, spans, err := mutate([]sandbox.File{{Path: "x.go", Data: []byte(src)}, {Path: "main.go", Data: []byte("package main\nvar s = http.Server{Handler: h}\n")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	drop := map[int]bool{}
	i := strings.Index(strings.Split(string(files[0].Data), "\n")[2], "Int(")
	if n := drops("./x.go:3:"+itoa(i+1)+": array length must be constant\n", files, spans, drop); n != 1 || !drop[1] {
		t.Errorf("%d %v\n%s", n, drop, files[0].Data)
	}
}

// After column 255 the compiler names only the line.
func TestDropsWithoutColumn(t *testing.T) {
	files := []sandbox.File{{Path: "x.go", Data: []byte("a\nbbbb\nc\n")}}
	drop := map[int]bool{}
	if n := drops("./x.go:2: invalid operation\n", files, map[string][]span{"x.go": {{1, 0, 1}, {2, 3, 5}, {3, 7, 8}}}, drop); n != 1 || !drop[2] {
		t.Error(n, drop)
	}
}

func itoa(n int) string { return string(rune('0'+n/10)) + string(rune('0'+n%10)) }

func TestBuiltSQL(t *testing.T) {
	src := `package main
const cols = "a, b"
func f(id string) {
	db.Query(ctx, "SELECT "+cols+" FROM t WHERE id = $1", id)
	db.Query(ctx, "SELECT a FROM t WHERE id = "+id)
	db.Exec(ctx, fmt.Sprintf("DELETE FROM %s", id))
	r.URL.Query()
	cols := id
	tx.QueryRow(ctx, "SELECT "+cols)
	b.Queue("DELETE FROM t WHERE id = $1", id)
	b.Queue("DELETE FROM t WHERE id = " + id)
}`
	l, err := Go.BuiltSQL(t.Context(), nil, []sandbox.File{{Path: "x.go", Data: []byte(src)}})
	if got := strings.Join(l, " "); err != nil || got != "x.go:5 x.go:6 x.go:9 x.go:11" {
		t.Error(got, err)
	}
}

// A changed pool size still leaves Ferry's own main.go, any other change doesn't.
func TestSkeletonMain(t *testing.T) {
	src := strings.ReplaceAll(mainGo, "{{DATABASE_ENV}}", "DB_URL")
	for _, c := range []struct {
		old, new string
		want     bool
	}{
		{"", "", true},
		{"cfg.MaxConns = 10", "cfg.MaxConns = 25", true},
		{"cfg.MaxConns = 10", "cfg.MaxConns = 0", false},
		{"cfg.MaxConns = 10", "cfg.MaxConns = 10 + f()", false},
		{"20*time.Second", "2*time.Second", false},
	} {
		if c.old != "" && !strings.Contains(src, c.old) {
			t.Fatalf("%q isn't in main.go", c.old)
		}
		if got := skeletonMain([]byte(strings.Replace(src, c.old, c.new, 1))); got != c.want {
			t.Errorf("%q in place of %q: %v, want %v", c.new, c.old, got, c.want)
		}
	}
}
