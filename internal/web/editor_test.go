package web

import (
	"strings"
	"testing"
)

func TestChangedSourcesIncludesUntruncatedLines(t *testing.T) {
	prefix := strings.Repeat("x", 1<<10)
	before, after := changedSources(
		map[string]string{"script.js": prefix + "old", "removed.css": "body {}", "same.html": "Unchanged"},
		map[string]string{"script.js": prefix + "new", "added.txt": "addition", "same.html": "Unchanged"},
	)
	if !strings.Contains(before, prefix+"old") || !strings.Contains(after, prefix+"new") ||
		!strings.HasPrefix(before, "=== added.txt ===\n[file absent]") ||
		!strings.Contains(after, "=== removed.css ===\n[file absent]") ||
		strings.Contains(before+after, "same.html") {
		t.Fatalf("changed-source view omitted or misrepresented a file")
	}
}
