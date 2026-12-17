package store

import (
	"regexp"
	"strings"
	"testing"
)

// Slugs must satisfy the preview origin's /live/{slug}/ pattern.
var previewSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func TestTitleSlug(t *testing.T) {
	for title, want := range map[string]string{
		"I Ching · 周易":                 "i-ching",
		"易傳序 · Preface to the Changes": "preface-to-the-changes",
		"Zhuangzi · Inner Chapters":    "zhuangzi-inner-chapters",
		"Café & Books":                 "cafe-books",
		"圖書一／附錄":                       "圖書一-附錄",
		"कठोपनिषद्":                    "कठोपनिषद्",
		"…":                            "page",
		"\uFF9E":                       "page",
	} {
		if got := titleSlug(title); got != want {
			t.Errorf("titleSlug(%q) = %q, want %q", title, got, want)
		}
	}
}

func TestSubpageURLSlug(t *testing.T) {
	for _, slug := range []string{"", "reading-room", "volume-2", strings.Repeat("a", 48)} {
		if !validSubpageURLSlug(slug) {
			t.Errorf("rejected valid URL name %q", slug)
		}
	}
	for _, slug := range []string{"-leading", "trailing-", "double--dash", "Uppercase", "two words", "研究", "a/b", "a%2fb", "name?query", "name#anchor", strings.Repeat("a", 49), "personal-0a1b2c3d-0000-4000-8000-00000000abcd"} {
		if validSubpageURLSlug(slug) {
			t.Errorf("accepted invalid URL name %q", slug)
		}
	}
}

func TestCommunitySlug(t *testing.T) {
	for name, want := range map[string]string{
		"Hacker House":      "hacker-house",
		"  Café -- Club!  ": "cafe-club",
		"北京 Rust 用户组":       "rust",
		"北京黑客":              "",
		"C++":               "c",
		"ﬁx-it":             "fix-it",
		"":                  "",
	} {
		got := communitySlug(name)
		if got != want {
			t.Errorf("communitySlug(%q) = %q, want %q", name, got, want)
		}
		if got != "" && !previewSlug.MatchString(got) {
			t.Errorf("communitySlug(%q) = %q is not a preview slug", name, got)
		}
	}
	long := communitySlug(strings.Repeat("abcdefghi ", 10))
	if len(long) > 48 || !previewSlug.MatchString(long+"-abcdef") {
		t.Errorf("long slug %q does not leave room for a suffix", long)
	}
	if !personalSlug.MatchString(communitySlug("Personal 0a1b2c3d-0000-4000-8000-00000000abcd")) {
		t.Error("a name matching a member page slug must be reserved")
	}
}
