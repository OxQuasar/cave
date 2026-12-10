// Package link validates user-supplied links. It never fetches them.
package link

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// BlockedSchemes is also used by the trusted shell's preview link bridge.
// Keep browser-internal, executable, and nested-URL schemes out of bookmarks.
const BlockedSchemes = `^(about|blob|data|devtools|file|filesystem|intent|jar|javascript|ms-appx(-web)?|ms-browser-extension|ms-its|ms-local-stream|resource|vbscript|view-source|wyciwyg|(chrome|edge|moz|opera|safari|webkit)([-+].*)?)$`

var blockedSchemes = regexp.MustCompile(BlockedSchemes)

// Bookmark accepts absolute web and app links. inferHTTPS is only for user
// input; consumers of stored bookmarks must require an explicit scheme.
func Bookmark(raw string, inferHTTPS bool) string {
	const maxBytes = 2048
	if len(raw) > maxBytes || !utf8.ValidString(raw) || strings.ContainsRune(raw, '\\') || strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if inferHTTPS && u.Scheme == "" {
		raw = "https://" + raw
		u, err = url.Parse(raw)
		if err != nil || !strings.Contains(strings.TrimSuffix(u.Hostname(), "."), ".") {
			return ""
		}
	}
	if len(raw) > maxBytes || u.Scheme == "" || len(raw) <= len(u.Scheme)+1 || u.User != nil || blockedSchemes.MatchString(u.Scheme) {
		return ""
	}
	if (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() == "" {
		return ""
	}
	return raw
}
