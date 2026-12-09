package ai

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"strings"
	"unicode/utf8"
)

// Fake is a stateless demo provider. It uses the real runner's read and apply
// tools to append a visible, escaped prompt to index.html, then acknowledges it.
// It reports a rough token estimate (4 bytes per token) so demos show usage.
type Fake struct{}

var _ Provider = Fake{}

func (Fake) Turn(ctx context.Context, req Request) (Turn, error) {
	if err := ctx.Err(); err != nil {
		return Turn{}, err
	}
	if len(req.Tools) == 0 && req.MaxOutput > 0 {
		return Turn{}, errors.New("demo mode cannot summarize conversations")
	}
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			turn, err := fakeTurn(ctx, req.Messages[i].Content, req.Messages[i+1:], req.OnText)
			if err == nil {
				turn.Usage = fakeUsage(req, turn)
			}
			return turn, err
		}
	}
	return Turn{}, errors.New("fake provider requires a user message")
}

func fakeUsage(req Request, turn Turn) *Usage {
	in := len(req.System) + len(req.ProjectContext)
	for _, m := range req.Messages {
		in += len(m.Content)
	}
	out := len(turn.Text)
	for _, c := range turn.Calls {
		out += len(c.Input)
	}
	return &Usage{Model: "demo", Input: int64(in/4 + 1), Output: int64(out/4 + 1)}
}

func fakeTurn(ctx context.Context, prompt string, recent []Message, onText func(string) error) (Turn, error) {
	var page strings.Builder
	var next int
	var found bool
	for _, msg := range recent {
		if msg.Role != "tool" {
			continue
		}
		var result toolResult
		if err := json.Unmarshal([]byte(msg.Content), &result); err != nil {
			return Turn{}, errors.New("fake received an invalid tool result")
		}
		switch msg.ToolCallID {
		case "fake-apply":
			if !result.OK {
				return Turn{}, errors.New("fake draft change failed: " + result.Error)
			}
			return fakeText(ctx, onText, "Updated index.html. ", "The change is in your draft preview.")
		case "fake-read":
			found = true
			if !result.OK && result.Error != "not_found" {
				return Turn{}, errors.New("fake draft read failed: " + result.Error)
			}
			if result.Content != nil {
				page.WriteString(*result.Content)
			}
			next = 0
			if result.NextOffset != nil {
				next = *result.NextOffset
			}
		}
	}
	// Read small pages in full. For a large page, use an exact prefix edit
	// rather than spending the entire demo turn reading it back.
	if !found || (next != 0 && next < 2*maxRead) {
		return fakeCall("fake-read", "read", readArgs{Path: "index.html", Offset: next})
	}
	prompt = strings.TrimSpace(prompt)
	if len(prompt) > 512 {
		end := 512
		for !utf8.RuneStart(prompt[end]) {
			end--
		}
		prompt = prompt[:end] + "…"
	}
	addition := "\n<section data-cave-demo><h2>Draft update</h2><p>" + html.EscapeString(prompt) + "</p></section>\n"
	content := page.String()
	c := change{Op: "write", Path: "index.html", Content: &content}
	if next != 0 {
		end := min(len(content), 1024)
		for end < len(content) && !utf8.RuneStart(content[end]) {
			end--
		}
		prefix := content[:end]
		// Keep the document's leading doctype in place when there is one.
		insert := 0
		if strings.HasPrefix(strings.ToLower(prefix), "<!doctype") {
			insert = strings.IndexByte(prefix, '>') + 1
		}
		replacement := prefix[:insert] + addition + prefix[insert:]
		c = change{Op: "edit", Path: "index.html", OldString: &prefix, NewString: &replacement}
	} else if content == "" {
		content = "<!doctype html>\n<html><head><meta charset=\"utf-8\"><title>Cave draft</title></head><body>" + addition + "</body></html>\n"
	} else {
		at := strings.LastIndex(strings.ToLower(content), "</body>")
		// Only use the lowercased index if casing didn't shift byte offsets.
		// On ordinary HTML, the closing tag is a compact exact-match edit.
		if at >= 0 && at+len("</body>") <= len(content) && strings.EqualFold(content[at:at+len("</body>")], "</body>") {
			old := content[at : at+len("</body>")]
			if strings.Count(content, old) == 1 {
				replacement := addition + old
				c = change{Op: "edit", Path: "index.html", OldString: &old, NewString: &replacement}
			} else {
				content = content[:at] + addition + content[at:]
			}
		} else {
			content += addition
		}
	}
	return fakeCall("fake-apply", "apply", map[string]any{"changes": []change{c}})
}

func fakeText(ctx context.Context, onText func(string) error, chunks ...string) (Turn, error) {
	for _, chunk := range chunks {
		if err := ctx.Err(); err != nil {
			return Turn{}, err
		}
		if onText != nil {
			if err := onText(chunk); err != nil {
				return Turn{}, err
			}
		}
	}
	return Turn{Text: strings.Join(chunks, "")}, ctx.Err()
}

func fakeCall(id, name string, args any) (Turn, error) {
	input, err := json.Marshal(args)
	if err != nil {
		return Turn{}, err
	}
	return Turn{Calls: []ToolCall{{ID: id, Name: name, Input: input}}}, nil
}
