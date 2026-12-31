package httpapi

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The dashboard uses the colors that DESIGN.md describes, in both themes.
func TestDesignColors(t *testing.T) {
	doc, err := os.ReadFile("../../DESIGN.md")
	if err != nil {
		t.Fatal(err)
	}
	css, err := webFiles.ReadFile("web/assets/app.css")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(doc), "\ncolors:\n")
	rest, _, _ = strings.Cut(rest, "\ntypography:")
	light, dark, _ := strings.Cut(rest, "\n  dark:\n")
	color := regexp.MustCompile(`(?m)^\s+([a-z-]+): "(#[0-9A-F]{6})"$`)
	darks := map[string]string{}
	for _, m := range color.FindAllStringSubmatch(dark, -1) {
		darks[m[1]] = m[2]
	}
	lights := color.FindAllStringSubmatch(light, -1)
	if len(lights) != 24 || len(darks) != 24 {
		t.Errorf("%d light and %d dark colors in DESIGN.md", len(lights), len(darks))
	}
	for _, m := range lights {
		if want := "--" + m[1] + ": light-dark(" + strings.ToLower(m[2]+", "+darks[m[1]]) + ");"; !strings.Contains(string(css), want) {
			t.Errorf("app.css doesn't have %s", want)
		}
	}
}

func TestSpan(t *testing.T) {
	for d, want := range map[time.Duration]string{time.Second: "second", 15 * time.Second: "15 seconds", time.Minute: "minute", 90 * time.Second: "90 seconds", 2 * time.Hour: "2 hours"} {
		if got := span(d); got != want {
			t.Errorf("%s: %s", d, got)
		}
	}
}

func TestNewFlow(t *testing.T) {
	// A quarter of the trunk, which is 60 high, goes to the new service.
	f := newFlow("split", 25, 1)
	if f.Old != 75 || f.OldEdge != "M420 80C600 80 620 32.5 800 32.5H1000M420 125C600 125 620 77.5 800 77.5H1000" ||
		f.NewBody != "M420 125C600 125 620 157.5 800 157.5H1000V172.5H800C620 172.5 600 140 420 140z" {
		t.Errorf("%+v", f)
	}
}

func TestNum(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 184220: "184,220", 1234567: "1,234,567"} {
		if got := num(n); got != want {
			t.Errorf("%d: %s", n, got)
		}
	}
}
