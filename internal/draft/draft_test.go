package draft

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestValidPath(t *testing.T) {
	for _, path := range []string{"index.html", "assets/theme.min.css", "scripts/_main.js", "docs/readme.txt"} {
		if !ValidPath(path) {
			t.Errorf("rejected %q", path)
		}
	}
	for _, path := range []string{"", "/index.html", "../index.html", "./index.html", "assets/../x.css", "assets//x.css",
		"assets/%2e%2e/x.js", "a%2fb.css", `a\b.css`, "index.html?x", "index.html#x", "a\x00.js", ".private.js", "a./b.js", "x.svg", "x.php", strings.Repeat("a", 256) + ".js"} {
		if ValidPath(path) {
			t.Errorf("accepted %q", path)
		}
	}
}

func TestValidate(t *testing.T) {
	boundary := strings.Repeat("a", MaxBytes-len("index.html"))
	if err := Validate(map[string]string{"index.html": boundary}); err != nil {
		t.Fatal(err)
	}
	for _, files := range []map[string]string{
		nil, {"style.css": ""}, {"index.html": boundary + "!"}, {"index.html": "", "x.js": "\x00"},
		{"index.html": "\xff"}, {"index.html": "", "index.html/nested/example.js": ""}, {"index.html": "", "../escape.js": ""},
	} {
		if err := Validate(files); err == nil {
			t.Error("invalid snapshot was accepted")
		}
	}
}

func TestDiff(t *testing.T) {
	base := map[string]string{"a.css": "", "index.html": "<p>before</p>\n", "same.js": "same"}
	candidate := map[string]string{"index.html": "<p>after</p>", "same.js": "same", "z.js": ""}
	got := Diff(base, candidate)
	want := "Removed \"a.css\"\nModified \"index.html\"\n@@ around line 1 @@\n-<p>before</p>\n+<p>after</p>\n\\ No newline at end of file\nAdded \"z.js\"\n"
	if got != want || Diff(base, base) != "" {
		t.Fatalf("unexpected diff:\n%s", got)
	}
}

func TestDiffShowsDistantEdits(t *testing.T) {
	unchanged := strings.Repeat("same line\n", 100)
	before := map[string]string{"index.html": "old first\n" + unchanged + "old last\n"}
	after := map[string]string{"index.html": "new first\n" + unchanged + "new last\n"}
	got := Diff(before, after)
	for _, line := range []string{"-old first", "+new first", "-old last", "+new last"} {
		if !strings.Contains(got, line) {
			t.Fatalf("diff omitted %q:\n%s", line, got)
		}
	}
}

func TestDiffIsBounded(t *testing.T) {
	candidate := map[string]string{}
	for i := 0; i < 30; i++ {
		candidate[fmt.Sprintf("%02d.js", i)] = strings.Repeat(strings.Repeat("界", 110)+"\n", 30)
	}
	got := Diff(nil, candidate)
	if len(got) > diffMaxBytes || !utf8.ValidString(got) || !strings.Contains(got, "diff truncated") || !strings.Contains(got, "more lines") {
		t.Fatalf("unexpected bounded diff of %d bytes", len(got))
	}
}
