// Package postboard defines the public contract of a page-scoped posting board.
package postboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

const Manifest = "boards.json"

var name = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func ValidName(s string) bool { return name.MatchString(s) }

const (
	Projects = "projects"
	Forum    = "forum"
)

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

func Builtin(id string) Board {
	if id == Projects {
		return Board{Label: "Project board", TitleRequired: true, Fields: []Field{
			{Key: "needs", Label: "Help needed", Required: true},
			{Key: "contact", Label: "Public contact link", Required: true},
		}}
	}
	return Board{Label: "Forum discussions", TitleRequired: true}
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
		if !ValidName(id) || id == Projects || id == Forum || !text(b.Label, 80) || len(b.Fields) > 8 {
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

func (b Board) Normalize(id string, c Content) (Content, error) {
	c.Title, c.Body = strings.TrimSpace(c.Title), strings.TrimSpace(c.Body)
	titleMax, bodyMax := 120, 2500
	if id == Projects {
		titleMax, bodyMax = 100, 1000
	}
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
		if id == Projects && f.Key == "contact" {
			if !ValidContact(value) {
				issues["fields."+f.Key] = "Use an HTTP(S) or mailto link."
			}
		} else if value != "" && !text(value, 500) {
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

func ValidContact(s string) bool {
	if len(s) > 2048 || strings.ContainsAny(s, " \\\t\r\n") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "http", "https":
		return u.Hostname() != ""
	case "mailto":
		address, err := mail.ParseAddress(u.Opaque)
		return len(u.Opaque) <= 254 && !strings.ContainsAny(s, "#%\x00") && u.RawQuery == "" && !u.ForceQuery &&
			err == nil && address.Name == "" && address.Address == u.Opaque
	}
	return false
}
