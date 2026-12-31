package convert

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"ferry/internal/convert/sandbox"
	"ferry/internal/convert/target"
	"ferry/internal/convert/trace"
)

// The HTTP package answers these by itself. docs/converting.md says so.
var rustRefuses = regexp.MustCompile("^[^?]*[<>`]|\\?.*[<>\"]")

// TestHoldout asks whether "proven" can be trusted. Its requests were made after
// the services were converted, and Ferry's tasks never showed them: one set by
// hand, and one by changing the examples at random. Every difference that it
// finds is one that the proof missed. docs/converting.md has the first results.
func TestHoldout(t *testing.T) {
	for _, c := range []string{"orders", "shop", "traps", "links", "tickets", "library",
		"orders-random", "shop-random", "traps-random", "links-random", "tickets-random", "library-random",
		"orders/rust", "shop/rust", "traps/rust", "orders-random/rust", "shop-random/rust", "traps-random/rust"} {
		t.Run(c, func(t *testing.T) {
			set, language, _ := strings.Cut(c, "/")
			name, _, _ := strings.Cut(set, "-")
			lang, folder := target.Go, name+"-converted"
			if language != "" {
				lang, folder = target.Rust, name+"-rust"
			}
			f, err := os.Open("testdata/holdout/" + set + ".jsonl")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			reqs, err := ReadRequests(f)
			if err != nil {
				t.Fatal(err)
			}
			p := load(t, examples+name+"-node")
			b := box(t)
			o, err := Install(ctx, b, p)
			if err != nil {
				t.Fatal(err)
			}
			want, changing, err := o.Baseline(ctx, reqs)
			if err != nil {
				t.Fatal(err)
			}
			files, err := lang.Read(examples + folder)
			if err != nil {
				t.Fatal(err)
			}
			built, err := lang.Build(ctx, b, files)
			if err != nil {
				t.Fatal(err)
			}
			s := &State{Config: p.Config}
			var got trace.Trace
			err = s.run(ctx, b, built, nil, func(v *sandbox.Service, db *sandbox.Database) (err error) {
				got, err = trace.Run(ctx, v.URL, db.Admin, reqs)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			diffs, err := trace.Compare(want, got, changing)
			if err != nil {
				t.Fatal(err)
			}
			bad := 0
			for i, d := range diffs {
				if len(d) == 0 {
					continue
				}
				if lang == target.Rust && rustRefuses.MatchString(reqs[i].Path) && got.Steps[i].Status == 400 {
					t.Logf("request %d, %s: a known limit of the Rust packages", i+1, short(reqs[i].Path, 80))
					continue
				}
				bad++
				var text []string
				for _, x := range d[:min(len(d), 3)] {
					text = append(text, short(x.String()+": "+short(show(want.Steps[i].At(x.Path)), 160)+" / "+short(show(got.Steps[i].At(x.Path)), 160), 400))
				}
				t.Errorf("request %d, %s %s %s\n    %s", i+1, reqs[i].Method, short(reqs[i].Path, 80), short(string(reqs[i].Body), 120), strings.Join(text, "\n    "))
			}
			t.Logf("%d of %d requests differ", bad, len(reqs))
		})
	}
}
