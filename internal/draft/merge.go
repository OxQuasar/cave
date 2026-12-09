package draft

import (
	"maps"
	"slices"
	"strings"
)

// File distinguishes a missing path from an existing empty file.
type File struct {
	Text   string
	Exists bool
}

type Conflict struct {
	Path              string
	Base, Draft, Live File
}

// Merge combines independent file and line edits. Conflicting paths are
// omitted from the result; callers must supply a resolution before saving.
func Merge(base, local, live map[string]string) (map[string]string, []Conflict) {
	paths := make(map[string]struct{}, len(base)+len(local)+len(live))
	for _, files := range []map[string]string{base, local, live} {
		for p := range files {
			paths[p] = struct{}{}
		}
	}
	file := func(files map[string]string, path string) File {
		body, ok := files[path]
		return File{body, ok}
	}
	merged := make(map[string]string, len(live))
	conflicts := make(map[string]Conflict)
	for path := range paths {
		b, d, l := file(base, path), file(local, path), file(live, path)
		var next File
		switch {
		case d == l || l == b:
			next = d
		case d == b:
			next = l
		default:
			if b.Exists && d.Exists && l.Exists {
				if text, ok := mergeLines(b.Text, d.Text, l.Text); ok {
					merged[path] = text
					continue
				}
			}
			conflicts[path] = Conflict{path, b, d, l}
			continue
		}
		if next.Exists {
			merged[path] = next.Text
		}
	}
	// Different paths can still conflict when one side uses a name as a
	// file and the other as a directory. Let the member choose both paths.
	present := func(path string) bool {
		_, ok := merged[path]
		return ok || conflicts[path].Path != ""
	}
	mark := func(path string) {
		conflicts[path] = Conflict{path, file(base, path), file(local, path), file(live, path)}
		delete(merged, path)
	}
	for path := range paths {
		if !present(path) {
			continue
		}
		for dir := path; ; {
			i := strings.LastIndexByte(dir, '/')
			if i < 0 {
				break
			}
			dir = dir[:i]
			if present(dir) {
				mark(dir)
				mark(path)
			}
		}
	}
	var ordered []Conflict
	for _, path := range slices.Sorted(maps.Keys(conflicts)) {
		ordered = append(ordered, conflicts[path])
	}
	return merged, ordered
}

type lineEdit struct {
	start, end int
	text       string
}

func mergeLines(base, local, live string) (string, bool) {
	// Bounded work: very large jointly-edited files get explicit resolution.
	if len(base)+len(local)+len(live) > 384<<10 {
		return "", false
	}
	lines := fileLines(base)
	d, ok := lineEdits(lines, fileLines(local))
	if !ok {
		return "", false
	}
	l, ok := lineEdits(lines, fileLines(live))
	if !ok {
		return "", false
	}
	var out strings.Builder
	// An edit may remove the final newline while another appends lines.
	// Never concatenate two such lines into silently broken source.
	midLine := false
	write := func(text string) bool {
		if text == "" {
			return true
		}
		if midLine {
			return false
		}
		out.WriteString(text)
		midLine = !strings.HasSuffix(text, "\n")
		return true
	}
	at := 0
	for len(d) > 0 || len(l) > 0 {
		var next lineEdit
		switch {
		case len(d) == 0:
			next, l = l[0], l[1:]
		case len(l) == 0:
			next, d = d[0], d[1:]
		case d[0] == l[0]:
			next, d, l = d[0], d[1:], l[1:]
		// Insertions at the same anchor, or at the start of a changed
		// range, are ambiguous. Adjacent replacements are independent.
		case d[0].start < l[0].start && d[0].end <= l[0].start:
			next, d = d[0], d[1:]
		case l[0].start < d[0].start && l[0].end <= d[0].start:
			next, l = l[0], l[1:]
		default:
			return "", false
		}
		for _, line := range lines[at:next.start] {
			if !write(line) {
				return "", false
			}
		}
		if !write(next.text) {
			return "", false
		}
		at = next.end
	}
	for _, line := range lines[at:] {
		if !write(line) {
			return "", false
		}
	}
	return out.String(), true
}

// lineEdits computes deterministic, contiguous changes against the same base.
func lineEdits(base, next []string) ([]lineEdit, bool) {
	start := commonLines(base, next)
	b, n := len(base), len(next)
	for b > start && n > start && base[b-1] == next[n-1] {
		b--
		n--
	}
	base, next = base[start:b], next[start:n]
	if (len(base)+1)*(len(next)+1) > 1<<20 {
		return nil, false
	}
	width := len(next) + 1
	lcs := make([]int, (len(base)+1)*width)
	for i := len(base) - 1; i >= 0; i-- {
		for j := len(next) - 1; j >= 0; j-- {
			at := i*width + j
			if base[i] == next[j] {
				lcs[at] = 1 + lcs[at+width+1]
			} else {
				lcs[at] = max(lcs[at+width], lcs[at+1])
			}
		}
	}
	var edits []lineEdit
	i, j := 0, 0
	for i < len(base) || j < len(next) {
		if i < len(base) && j < len(next) && base[i] == next[j] {
			i++
			j++
			continue
		}
		from, to := i, j
		for i < len(base) || j < len(next) {
			if i < len(base) && j < len(next) && base[i] == next[j] {
				break
			}
			if j < len(next) && (i == len(base) || lcs[i*width+j+1] > lcs[(i+1)*width+j]) {
				j++
			} else {
				i++
			}
		}
		edits = append(edits, lineEdit{start + from, start + i, strings.Join(next[to:j], "")})
	}
	return edits, true
}
