package draft

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	diffMaxBytes  = 16 << 10
	diffMaxSource = 256 << 10
	diffMaxLine   = 256
	diffMaxSide   = 24
	diffContext   = 2
	diffLookahead = 32
	diffLimit     = "… diff truncated …\n"
)

// Diff returns a deterministic, bounded plain-text review, not a patch.
// The caller must HTML-escape it when rendering it in a browser.
func Diff(base, candidate map[string]string) string {
	paths := make([]string, 0)
	for path, before := range base {
		if after, ok := candidate[path]; !ok || before != after {
			paths = append(paths, path)
		}
	}
	for path := range candidate {
		if _, ok := base[path]; !ok {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	var out strings.Builder
	write := func(line string) bool {
		if out.Len()+len(line)+len(diffLimit) > diffMaxBytes {
			return false
		}
		out.WriteString(line)
		return true
	}
	for _, path := range paths {
		before, existed := base[path]
		after, exists := candidate[path]
		header := "Modified"
		if !existed {
			header = "Added"
		} else if !exists {
			header = "Removed"
		}
		if !write(fmt.Sprintf("%s %q\n", header, path)) {
			out.WriteString(diffLimit)
			break
		}
		if len(before) > diffMaxSource || len(after) > diffMaxSource {
			// Don't allocate line indexes for large files just to truncate the
			// output. The review still exposes the complete escaped source.
			if write("  … file too large for inline diff …\n") {
				continue
			}
		} else if diffFile(write, before, after) {
			continue
		}
		out.WriteString(diffLimit)
		break
	}
	return out.String()
}

func diffFile(write func(string) bool, before, after string) bool {
	if before == after {
		return true // An empty file was added or removed; its header is the whole change.
	}
	oldLines, newLines := fileLines(before), fileLines(after)
	common := commonLines(oldLines, newLines)
	oldEnd, newEnd := len(oldLines), len(newLines)
	for oldEnd > common && newEnd > common && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}
	oldStart, newStart := common, common
	for oldStart < oldEnd || newStart < newEnd {
		drop, add := nextMatch(oldLines[oldStart:oldEnd], newLines[newStart:newEnd])
		oldNext, newNext := oldStart+drop, newStart+add
		contextStart := oldStart - min(common, diffContext)
		common = commonLines(oldLines[oldNext:oldEnd], newLines[newNext:newEnd])
		contextLen := common
		if oldNext+common == oldEnd && newNext+common == newEnd {
			contextLen += len(oldLines) - oldEnd
		}
		if !write(fmt.Sprintf("@@ around line %d @@\n", contextStart+1)) ||
			!writeLines(write, " ", oldLines[contextStart:oldStart]) ||
			!writeLines(write, "-", oldLines[oldStart:oldNext]) ||
			!writeLines(write, "+", newLines[newStart:newNext]) ||
			!writeLines(write, " ", oldLines[oldNext:oldNext+min(contextLen, diffContext)]) {
			return false
		}
		oldStart, newStart = oldNext+common, newNext+common
	}
	return true
}

func commonLines(a, b []string) int {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	return i
}

// Search a small neighborhood for a line at which to resume matching. This
// keeps distant edits in separate blocks without a full edit-distance matrix.
func nextMatch(a, b []string) (int, int) {
	for distance := 1; distance <= diffLookahead; distance++ {
		for i := max(0, distance-len(b)+1); i <= distance && i < len(a); i++ {
			j := distance - i
			if a[i] == b[j] {
				return i, j
			}
		}
	}
	return len(a), len(b)
}

func fileLines(body string) []string {
	if body == "" {
		return nil
	}
	lines := strings.SplitAfter(body, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func writeLines(write func(string) bool, prefix string, lines []string) bool {
	for i, raw := range lines {
		if i == diffMaxSide {
			return write(fmt.Sprintf("%s… %d more lines …\n", prefix, len(lines)-i))
		}
		line := strings.TrimSuffix(raw, "\n")
		if len(line) > diffMaxLine {
			end := diffMaxLine
			for !utf8.RuneStart(line[end]) {
				end--
			}
			line = line[:end] + "…"
		}
		if !write(prefix+line+"\n") || (!strings.HasSuffix(raw, "\n") && !write("\\ No newline at end of file\n")) {
			return false
		}
	}
	return true
}
