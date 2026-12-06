package ai

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// validJSONObject rejects duplicate keys and lone surrogate escapes before
// encoding/json can silently overwrite a field or substitute Unicode bytes.
func validJSONObject(raw []byte) bool {
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte{'{'}) || !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++ // Skip an escaped backslash, quote, etc.
		if raw[i] != 'u' {
			continue
		}
		cp := hex4(raw[i+1 : i+5]) // json.Valid already checked the four digits.
		i += 4
		if cp >= 0xd800 && cp <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			low := hex4(raw[i+3 : i+7])
			if low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		} else if cp >= 0xdc00 && cp <= 0xdfff {
			return false
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return uniqueJSON(d, 0)
}

func hex4(b []byte) int {
	n := 0
	for _, c := range b {
		n *= 16
		switch {
		case c >= 'a':
			n += int(c-'a') + 10
		case c >= 'A':
			n += int(c-'A') + 10
		case c >= '0' && c <= '9':
			n += int(c - '0')
		default:
			return -1
		}
	}
	return n
}

func uniqueJSON(d *json.Decoder, depth int) bool {
	if depth > 32 {
		return false
	}
	tok, err := d.Token()
	if err != nil {
		return false
	}
	switch tok {
	case json.Delim('{'):
		seen := make(map[string]struct{})
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return false
			}
			// encoding/json maps struct fields case-insensitively.
			folded := strings.ToLower(strings.ToUpper(key.(string)))
			if _, duplicate := seen[folded]; duplicate || !uniqueJSON(d, depth+1) {
				return false
			}
			seen[folded] = struct{}{}
		}
	case json.Delim('['):
		for d.More() {
			if !uniqueJSON(d, depth+1) {
				return false
			}
		}
	default:
		return true
	}
	_, err = d.Token()
	return err == nil
}
