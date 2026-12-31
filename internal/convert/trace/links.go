package trace

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"ferry/internal/compare"
)

// Link says that a value that changes by itself is the same one as an earlier
// value. Without links, any recent time or any random ID would pass.
type Link struct {
	Path   []string `json:"path"`
	Step   int      `json:"step"`
	To     []string `json:"to"`
	Within bool     `json:"within,omitempty"` // the earlier value is a part of this one
}

type leaf struct {
	step  int
	path  []string
	value string
}

// leaves lists the values that change by themselves and are long enough to be
// recognised, in the order: earlier requests first, and answers before rows.
func (t Trace) leaves(v []Volatile) (out []leaf) {
	for i, s := range t.Steps {
		tree := s.tree()
		paths := slices.Clone(v[i].Form)
		slices.SortFunc(paths, func(a, b []string) int { return strings.Compare(order(a), order(b)) })
		for _, p := range paths {
			if c := canonical(at(tree, p)); c != "" {
				out = append(out, leaf{i, p, c})
			}
		}
	}
	return out
}

func order(p []string) string {
	return strconv.Itoa(slices.Index([]string{"body", "header", "rows"}, p[0])) + strings.Join(p, "\x00")
}

// canonical makes equal values look equal: the same moment is written in
// several ways, and services usually cut times to milliseconds.
func canonical(v any) string {
	if t, ok := compare.Time(v); ok {
		if text, isText := v.(string); isText && !strings.Contains(text, ".") || !isText && len(fmt.Sprint(v)) == 10 {
			return "" // whole seconds are often equal by chance
		}
		return "time " + strconv.FormatInt(t.UnixMilli(), 10)
	}
	switch x := v.(type) {
	case string:
		if len(x) >= 8 {
			return x
		}
	case json.Number:
		if len(x) >= 10 {
			return x.String()
		}
	}
	return ""
}

// links finds the first earlier value that each value repeats. Values that
// repeat nothing from an earlier request are fresh.
func links(ls []leaf) (link map[string]Link, fresh map[string]bool) {
	link, fresh = map[string]Link{}, map[string]bool{}
	first := map[string]leaf{}
	var texts []leaf
	for _, l := range ls {
		if f, seen := first[l.value]; seen {
			link[l.key()] = Link{l.path, f.step, f.path, false}
			continue
		}
		first[l.value] = l
		isTime := strings.HasPrefix(l.value, "time ")
		part := -1
		if !isTime {
			part = slices.IndexFunc(texts, func(t leaf) bool { return strings.Contains(l.value, t.value) })
			texts = append(texts, l)
		}
		if part >= 0 {
			link[l.key()] = Link{l.path, texts[part].step, texts[part].path, true}
		} else {
			fresh[l.key()] = true
		}
	}
	return link, fresh
}

// equal allows a millisecond between times: a database column rounds them, and
// most services cut them off.
func equal(a, b string) bool {
	x, ok1 := strings.CutPrefix(a, "time ")
	y, ok2 := strings.CutPrefix(b, "time ")
	if !ok1 || !ok2 {
		return a == b
	}
	n, err1 := strconv.ParseInt(x, 10, 64)
	m, err2 := strconv.ParseInt(y, 10, 64)
	return err1 == nil && err2 == nil && n-m <= 1 && m-n <= 1
}

func (l leaf) key() string { return strconv.Itoa(l.step) + "\x00" + strings.Join(l.path, "\x00") }

// learnLinks keeps what is true in every run. Coincidences don't last.
func learnLinks(ts []Trace, v []Volatile) {
	link, fresh := links(ts[0].leaves(v))
	for _, t := range ts[1:] {
		l2, f2 := links(t.leaves(v))
		for k, l := range link {
			if m, ok := l2[k]; !ok || m.Step != l.Step || m.Within != l.Within || !slices.Equal(m.To, l.To) {
				delete(link, k)
			}
		}
		for k := range fresh {
			if !f2[k] {
				delete(fresh, k)
			}
		}
	}
	for _, l := range ts[0].leaves(v) {
		if k, ok := link[l.key()]; ok {
			v[l.step].Links = append(v[l.step].Links, k)
		} else if fresh[l.key()] {
			v[l.step].Fresh = append(v[l.step].Fresh, l.path)
		}
	}
}

// checkLinks adds a difference for each relation that no longer holds.
func checkLinks(t Trace, v []Volatile, out [][]compare.Difference) {
	type use struct {
		step int
		name string
	}
	trees := make([]any, len(t.Steps))
	for i, s := range t.Steps {
		trees[i] = s.tree()
	}
	before := map[string]use{} // values of earlier requests
	for i := range v {
		for _, l := range v[i].Links {
			got, want := canonical(at(trees[i], l.Path)), canonical(at(trees[l.Step], l.To))
			if got == "" || want == "" || l.Within && !strings.Contains(got, want) || !l.Within && !equal(got, want) {
				where := "in this request"
				if l.Step != i {
					where = fmt.Sprintf("of request %d", l.Step+1)
				}
				out[i] = append(out[i], compare.Difference{Path: l.Path, What: "should repeat " + strings.Join(l.To, ".") + " " + where})
			}
		}
		for _, p := range v[i].Fresh {
			if u, old := before[canonical(at(trees[i], p))]; old {
				out[i] = append(out[i], compare.Difference{Path: p, What: fmt.Sprintf("should be a new value, but repeats %s of request %d", u.name, u.step+1)})
			}
		}
		for _, p := range v[i].Form {
			if c := canonical(at(trees[i], p)); c != "" {
				if _, seen := before[c]; !seen {
					before[c] = use{i, strings.Join(p, ".")}
				}
			}
		}
	}
}
