package nodejs

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
)

// sourceMap leads from compiled JavaScript back to what a person wrote.
type sourceMap struct {
	sources []string
	lines   [][]segment // by line of the compiled file
}

type segment struct{ col, source, line int }

const base64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

func readMap(file, text string) *sourceMap {
	var m struct {
		SourceRoot string
		Sources    []string
		Mappings   string
	}
	if json.Unmarshal([]byte(text), &m) != nil || m.Mappings == "" {
		return nil
	}
	out := &sourceMap{}
	for _, s := range m.Sources {
		out.sources = append(out.sources, path.Join(path.Dir(file), m.SourceRoot, s))
	}
	source, line := 0, 0
	for _, l := range strings.Split(m.Mappings, ";") {
		col := 0
		var segs []segment
		for _, s := range strings.Split(l, ",") {
			f := numbers(s)
			if len(f) == 0 {
				continue
			}
			col += f[0]
			if len(f) >= 4 {
				source, line = source+f[1], line+f[2]
				segs = append(segs, segment{col, source, line + 1})
			}
		}
		out.lines = append(out.lines, segs)
	}
	return out
}

// numbers reads the numbers of a segment (base 64, five bits each, sign last).
func numbers(s string) (out []int) {
	n, shift := 0, 0
	for _, c := range s {
		d := strings.IndexRune(base64, c)
		if d < 0 {
			return nil
		}
		n |= (d & 31) << shift
		if shift += 5; d&32 != 0 {
			continue
		}
		if v := n >> 1; n&1 == 1 {
			out = append(out, -v)
		} else {
			out = append(out, v)
		}
		n, shift = 0, 0
	}
	return out
}

// find returns the source of a place. Lines count from 1 and columns from 0.
// It returns false for code that the compiler added.
func (m *sourceMap) find(line, col int) (file string, at int, ok bool) {
	if line < 1 || line > len(m.lines) || len(m.lines[line-1]) == 0 {
		return "", 0, false
	}
	segs := m.lines[line-1]
	i, exact := slices.BinarySearchFunc(segs, col, func(s segment, c int) int { return s.col - c })
	if !exact && i > 0 {
		i--
	}
	if s := segs[i]; s.source >= 0 && s.source < len(m.sources) {
		return m.sources[s.source], s.line, true
	}
	return "", 0, false
}
