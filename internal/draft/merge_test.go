package draft

import (
	"maps"
	"testing"
)

func TestMergePathCollision(t *testing.T) {
	base := map[string]string{"index.html": "homepage"}
	local := map[string]string{"index.html": "homepage", "theme.js": "script", "keep.txt": "separate edit"}
	live := map[string]string{"index.html": "homepage", "theme.js/main.css": "style"}
	merged, conflicts := Merge(base, local, live)
	if len(conflicts) != 2 || conflicts[0].Path != "theme.js" || conflicts[1].Path != "theme.js/main.css" || merged["keep.txt"] != "separate edit" || len(merged) != 2 {
		t.Fatalf("files = %#v; conflicts = %#v", merged, conflicts)
	}
}

func TestMerge(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		base, local, live, want map[string]string
		conflict                string
	}{
		{"independent files and lines", map[string]string{"index.html": "a\nb\nc\nd\ne\n", "old.txt": "old"}, map[string]string{"index.html": "A\nb\nc\nd\nE\n", "mine.js": "mine"}, map[string]string{"index.html": "a\nb\nC\nd\ne\n", "old.txt": "old", "live.css": "live"}, map[string]string{"index.html": "A\nb\nC\nd\nE\n", "mine.js": "mine", "live.css": "live"}, ""},
		{"adjacent replacements", map[string]string{"index.html": "a\nb"}, map[string]string{"index.html": "A\nb"}, map[string]string{"index.html": "a\nB"}, map[string]string{"index.html": "A\nB"}, ""},
		{"competing insertions", map[string]string{"index.html": "a\nb"}, map[string]string{"index.html": "a\nx\nb"}, map[string]string{"index.html": "a\ny\nb"}, nil, "index.html"},
		{"shared insertion with independent edits", map[string]string{"index.html": "a\nb\nc\nd\ne"}, map[string]string{"index.html": "A\nb\nc\nx\nd\ne"}, map[string]string{"index.html": "a\nb\nc\nx\nd\nE"}, map[string]string{"index.html": "A\nb\nc\nx\nd\nE"}, ""},
		{"removed final newline vs append", map[string]string{"index.html": "const x = 1\n"}, map[string]string{"index.html": "const x = 2"}, map[string]string{"index.html": "const x = 1\nboot()\n"}, nil, "index.html"},
		{"conflicting line", map[string]string{"index.html": "a"}, map[string]string{"index.html": "b"}, map[string]string{"index.html": "c"}, nil, "index.html"},
		{"delete versus edit", map[string]string{"empty.txt": ""}, nil, map[string]string{"empty.txt": "changed"}, nil, "empty.txt"},
		{"same add", nil, map[string]string{"new.txt": ""}, map[string]string{"new.txt": ""}, map[string]string{"new.txt": ""}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merged, conflicts := Merge(tc.base, tc.local, tc.live)
			if !maps.Equal(merged, tc.want) {
				t.Fatalf("files = %#v, want %#v", merged, tc.want)
			}
			if tc.conflict == "" && len(conflicts) != 0 || tc.conflict != "" && (len(conflicts) != 1 || conflicts[0].Path != tc.conflict) {
				t.Fatalf("conflicts = %#v", conflicts)
			}
		})
	}
}
