// Package postboard defines the public contract of a page-scoped posting board.
package postboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

const Manifest = "boards.json"
const Forum = "forum" // Reserved for Cave's native Forum, not a canvas board.

var name = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func ValidName(s string) bool { return name.MatchString(s) }

func ValidBoardName(s string) bool { return s != Forum && ValidName(s) }

type Board struct {
	Label         string  `json:"label"`
	TitleRequired bool    `json:"titleRequired,omitempty"`
	Fields        []Field `json:"fields,omitempty"`
}

type Field struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Required bool   `json:"required,omitempty"`
}

type FieldErrors map[string]string

func (FieldErrors) Error() string { return "invalid post fields" }

type Content struct {
	Title  string            `json:"title,omitempty"`
	Body   string            `json:"body"`
	Fields map[string]string `json:"fields,omitempty"`
}

// Parse accepts declarative field definitions, never endpoints or permissions.
// Board keys are stable identifiers; fields and labels may change on publication.
func Parse(raw string) (map[string]Board, error) {
	if len(raw) > 32<<10 {
		return nil, errors.New("board definitions exceed 32 KiB")
	}
	var boards map[string]Board
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&boards); err != nil {
		return nil, err
	}
	if boards == nil || d.Decode(new(any)) != io.EOF || len(boards) > 32 {
		return nil, errors.New("expected one object with up to 32 named boards")
	}
	for id, b := range boards {
		if !ValidBoardName(id) || !text(b.Label, 80) || len(b.Fields) > 8 {
			return nil, fmt.Errorf("invalid board definition %q", id)
		}
		seen := make(map[string]bool, len(b.Fields))
		for _, f := range b.Fields {
			if !ValidName(f.Key) || !text(f.Label, 80) || seen[f.Key] {
				return nil, fmt.Errorf("invalid or repeated field %q in board %q", f.Key, id)
			}
			seen[f.Key] = true
		}
	}
	return boards, nil
}

func (b Board) Normalize(c Content) (Content, error) {
	c.Title, c.Body = strings.TrimSpace(c.Title), strings.TrimSpace(c.Body)
	const titleMax, bodyMax = 120, 2500
	issues := FieldErrors{}
	if (b.TitleRequired || c.Title != "") && !text(c.Title, titleMax) {
		issues["title"] = fmt.Sprintf("Enter a title up to %d characters.", titleMax)
	}
	if !text(c.Body, bodyMax) {
		issues["body"] = fmt.Sprintf("Enter text up to %d characters.", bodyMax)
	}
	fields := make(map[string]string, len(b.Fields))
	for _, f := range b.Fields {
		raw, present := c.Fields[f.Key]
		value := strings.TrimSpace(raw)
		if f.Required && value == "" {
			issues["fields."+f.Key] = "This field is required."
			continue
		}
		if !present {
			continue
		}
		if value != "" && !text(value, 500) {
			issues["fields."+f.Key] = "Use up to 500 characters."
		}
		fields[f.Key] = value
	}
	if len(fields) != len(c.Fields) {
		issues["fields"] = "Use only fields defined by this board."
	}
	if len(issues) != 0 {
		return Content{}, issues
	}
	c.Fields = fields
	return c, nil
}

func text(s string, max int) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && !strings.ContainsRune(s, '\x00') && utf8.RuneCountInString(s) <= max
}
