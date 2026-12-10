// Package draft validates and compares immutable page file snapshots.
package draft

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/OxQuasar/cave/internal/postboard"
)

const (
	MaxBytes     = 5 << 20
	MaxPathBytes = 255
	// Cave helpers are served by the preview listener, not editable source.
	StorageScriptPath = ".cave/storage.js"
	DataScriptPath    = ".cave/data.js"
)

// ValidPath accepts only canonical, relative paths to browser text files.
func ValidPath(path string) bool {
	if len(path) == 0 || len(path) > MaxPathBytes {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part[0] == '.' || part[len(part)-1] == '.' {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
				return false
			}
		}
	}
	switch {
	case path == postboard.Manifest, strings.HasSuffix(path, ".html"), strings.HasSuffix(path, ".css"), strings.HasSuffix(path, ".js"), strings.HasSuffix(path, ".txt"):
		return true
	default:
		return false
	}
}

// Validate requires index.html and bounds the combined bytes of names and contents.
func Validate(files map[string]string) error {
	if _, ok := files["index.html"]; !ok {
		return fmt.Errorf("snapshot requires index.html")
	}
	remaining := MaxBytes
	for path, body := range files {
		if !ValidPath(path) {
			return fmt.Errorf("invalid snapshot path %q", path)
		}
		remaining -= len(path)
		if len(body) > remaining {
			return fmt.Errorf("snapshot exceeds %d bytes", MaxBytes)
		}
		remaining -= len(body)
		if !utf8.ValidString(body) || strings.ContainsRune(body, '\x00') {
			return fmt.Errorf("snapshot file %q is not UTF-8 text without NUL bytes", path)
		}
		if path == postboard.Manifest {
			if _, err := postboard.Parse(body); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
		// Don't allow one path to refer to both a file and a directory.
		for end := strings.IndexByte(path, '/'); end >= 0; {
			if _, ok := files[path[:end]]; ok {
				return fmt.Errorf("snapshot file %q is also a directory", path[:end])
			}
			next := strings.IndexByte(path[end+1:], '/')
			if next < 0 {
				break
			}
			end += 1 + next
		}
	}
	return nil
}
