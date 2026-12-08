package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"unicode/utf8"
)

const (
	maxFiles = 64
	maxPath  = 255
	maxFile  = 64 << 10
	maxDraft = 512 << 10
	maxRead  = 16 << 10
	maxOps   = 16
)

var draftTools = []ToolDef{
	{"search_images", "Find public-domain or CC0 photos on Wikimedia Commons. Use short subject keywords only, never URLs, credentials or private text. Returns direct image URLs and credit links. When asked to choose an image for a page, use a matching image_url with apply.", json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`)},
	{"search_draft", "Find literal, case-sensitive text in the active draft. Returns paths, line numbers and short snippets. Optionally restrict to a path prefix.", json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"path_prefix":{"type":"string"}},"required":["query"],"additionalProperties":false}`)},
	{"check_preview", "Statically check the current draft snapshot for missing local links, scripts, stylesheets and uploaded images, including ordinary CSS asset references. Does not run scripts, render a page, or fetch external URLs. Run after committing an edit so you check the updated draft.", json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
	{"list", "List all draft file paths in sorted order.", json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
	{"read", "Read a UTF-8 draft file, returning exact text. Use next_offset when present to continue reading from that byte offset.", json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1,"maximum":16384}},"required":["path"],"additionalProperties":false}`)},
	{"apply", "Atomically apply changes in order to relative .html, .css, .js or .txt draft paths. write creates or replaces a whole file; edit replaces old_string only if it occurs exactly once (including whitespace); remove deletes an existing file except index.html. A failed change aborts the whole turn's edits.", json.RawMessage(`{"type":"object","properties":{"changes":{"type":"array","minItems":1,"maxItems":16,"items":{"type":"object","properties":{"op":{"type":"string","enum":["write","edit","remove"]},"path":{"type":"string"},"content":{"type":"string","description":"Required for write only"},"old_string":{"type":"string","description":"Required and nonempty for edit only"},"new_string":{"type":"string","description":"Required for edit only; can be empty"}},"required":["op","path"],"additionalProperties":false}}},"required":["changes"],"additionalProperties":false}`)},
}

func knownTool(name string) bool {
	if name == webSearchTool.Name {
		return true
	}
	for _, def := range draftTools {
		if name == def.Name {
			return true
		}
	}
	return false
}

func cloneDraft(files map[string]string) map[string]string {
	copy := make(map[string]string, len(files))
	maps.Copy(copy, files)
	return copy
}

func validPath(p string) bool {
	if p == "" || len(p) > maxPath {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part[0] == '.' || part[len(part)-1] == '.' {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_.-", c)) {
				return false
			}
		}
	}
	return strings.HasSuffix(p, ".html") || strings.HasSuffix(p, ".css") || strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".txt")
}

func validateDraft(files map[string]string) error {
	if len(files) > maxFiles {
		return errors.New("draft has too many files")
	}
	n := 0
	for path, content := range files {
		if !validPath(path) || !validFile(content) {
			return errors.New("draft has an invalid path or non-text/oversized file")
		}
		for i := range path {
			if path[i] == '/' {
				if _, ok := files[path[:i]]; ok {
					return errors.New("draft file path conflicts with a directory")
				}
			}
		}
		n += len(path) + len(content)
		if n > maxDraft {
			return errors.New("draft exceeds the total byte limit")
		}
	}
	return nil
}

func validFile(s string) bool {
	return len(s) <= maxFile && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

type change struct {
	Op        string  `json:"op"`
	Path      string  `json:"path"`
	Content   *string `json:"content,omitempty"`
	OldString *string `json:"old_string,omitempty"`
	NewString *string `json:"new_string,omitempty"`
}

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type toolResult struct {
	OK         bool            `json:"ok"`
	Error      string          `json:"error,omitempty"`
	Files      *[]string       `json:"files,omitempty"`
	Content    *string         `json:"content,omitempty"`
	NextOffset *int            `json:"next_offset,omitempty"`
	Images     *[]imageMatch   `json:"images,omitempty"`
	Matches    *[]draftMatch   `json:"matches,omitempty"`
	Issues     *[]previewIssue `json:"issues,omitempty"`
	Results    *[]WebResult    `json:"results,omitempty"`
	Truncated  bool            `json:"truncated,omitempty"`
}

// decodeArgs rejects unknown, duplicate and null fields rather than silently
// interpreting ambiguous or missing edits as writes of empty strings.
func decodeArgs(raw json.RawMessage, dst any, allowed ...string) error {
	// Called only after validateCalls has checked the whole argument tree.
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("expected a JSON object")
	}
	for d.More() {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		key := tok.(string) // JSON object keys are strings.
		valid := false
		for _, field := range allowed {
			valid = valid || key == field
		}
		if !valid {
			return errors.New("unknown argument field")
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return err
		}
		if string(value) == "null" {
			return errors.New("argument fields cannot be null")
		}
	}
	if dst == nil {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return errors.New("invalid argument field type")
	}
	return nil
}

type draftOp func(map[string]string) (toolResult, error)

func prepareTool(ctx context.Context, call ToolCall, tools runTools) (draftOp, string, error) {
	op, err := draftOperation(ctx, call, tools)
	if err != nil {
		return nil, "", err
	}
	// Only validated file paths, never tool arguments or search text, go to the UI.
	var file string
	if call.Name == "read" {
		var args readArgs
		_ = json.Unmarshal(call.Input, &args)
		file = args.Path
	} else if call.Name == "apply" {
		var args struct{ Changes []change }
		_ = json.Unmarshal(call.Input, &args)
		if len(args.Changes) == 1 {
			file = args.Changes[0].Path
		}
	}
	return op, file, nil
}

func draftOperation(ctx context.Context, call ToolCall, tools runTools) (draftOp, error) {
	switch call.Name {
	case "web_search":
		if tools.searchWeb == nil {
			return nil, errors.New("web search requires explicit public keywords")
		}
		if err := decodeArgs(call.Input, nil); err != nil {
			return nil, err
		}
		return func(map[string]string) (toolResult, error) {
			results, err := tools.searchWeb(ctx)
			if err != nil {
				return toolResult{Error: err.Error()}, nil
			}
			return toolResult{OK: true, Results: &results}, nil
		}, nil
	case "search_draft":
		var args struct {
			Query  string
			Prefix string `json:"path_prefix"`
		}
		if err := decodeArgs(call.Input, &args, "query", "path_prefix"); err != nil {
			return nil, err
		}
		if args.Query == "" || len(args.Query) > 240 || strings.ContainsAny(args.Query, "\r\n\x00") || len(args.Prefix) > maxPath {
			return nil, errors.New("expected a short literal query and optional path prefix")
		}
		return func(files map[string]string) (toolResult, error) {
			return findDraft(files, args.Query, args.Prefix), nil
		}, nil
	case "check_preview":
		if err := decodeArgs(call.Input, nil); err != nil {
			return nil, err
		}
		return func(files map[string]string) (toolResult, error) { return checkPreview(files, tools.images), nil }, nil
	case "search_images":
		var args struct{ Query string }
		if err := decodeArgs(call.Input, &args, "query"); err != nil {
			return nil, err
		}
		return func(map[string]string) (toolResult, error) {
			query := strings.Join(strings.Fields(args.Query), " ")
			if len(query) < 2 || len(query) > 120 || strings.ContainsAny(query, ":/?#@&=\\") {
				return toolResult{Error: "use 2 to 120 bytes of subject keywords, not a URL"}, nil
			}
			images, err := tools.searchImages(ctx, query)
			if err != nil {
				return toolResult{Error: err.Error()}, nil
			}
			return toolResult{OK: true, Images: &images}, nil
		}, nil
	case "list":
		if err := decodeArgs(call.Input, nil); err != nil {
			return nil, err
		}
		return func(files map[string]string) (toolResult, error) {
			paths := sortedPaths(files)
			return toolResult{OK: true, Files: &paths}, nil
		}, nil
	case "read":
		args := readArgs{Limit: maxRead}
		if err := decodeArgs(call.Input, &args, "path", "offset", "limit"); err != nil {
			return nil, err
		}
		if !validPath(args.Path) || args.Offset < 0 || args.Limit < 1 || args.Limit > maxRead {
			return nil, errors.New("invalid path or read range")
		}
		return func(files map[string]string) (toolResult, error) { return readDraft(files, args), nil }, nil
	case "apply":
		var args struct {
			Changes []json.RawMessage `json:"changes"`
		}
		if err := decodeArgs(call.Input, &args, "changes"); err != nil {
			return nil, err
		}
		if len(args.Changes) < 1 || len(args.Changes) > maxOps {
			return nil, errors.New("apply requires 1 to 16 changes")
		}
		changes := make([]change, len(args.Changes))
		for i, raw := range args.Changes {
			c := &changes[i]
			if err := decodeArgs(raw, c, "op", "path", "content", "old_string", "new_string"); err != nil {
				return nil, err
			}
			if !validPath(c.Path) {
				return nil, errors.New("invalid draft path")
			}
			valid := false
			switch c.Op {
			case "write":
				valid = c.Content != nil && validFile(*c.Content) && c.OldString == nil && c.NewString == nil
			case "edit":
				valid = c.Content == nil && c.OldString != nil && *c.OldString != "" && validFile(*c.OldString) && c.NewString != nil && validFile(*c.NewString)
			case "remove":
				valid = c.Path != "index.html" && c.Content == nil && c.OldString == nil && c.NewString == nil
			}
			if !valid {
				return nil, errors.New("invalid write, exact edit or removal")
			}
		}
		return func(files map[string]string) (toolResult, error) {
			return toolResult{OK: true}, applyChanges(files, changes)
		}, nil
	default:
		return nil, errors.New("unknown AI draft tool")
	}
}

func readDraft(files map[string]string, args readArgs) toolResult {
	s, ok := files[args.Path]
	if !ok {
		return toolResult{Error: "not_found"}
	}
	start := args.Offset
	if start > len(s) || (start < len(s) && !utf8.RuneStart(s[start])) {
		return toolResult{Error: "offset is out of range or splits a UTF-8 character"}
	}
	end := min(len(s), start+args.Limit)
	for end < len(s) && !utf8.RuneStart(s[end]) {
		end--
	}
	if end == start && end < len(s) {
		_, width := utf8.DecodeRuneInString(s[start:])
		end += width // A short limit still returns one whole character.
	}
	text := s[start:end]
	result := toolResult{OK: true, Content: &text}
	if end < len(s) {
		result.NextOffset = &end
	}
	return result
}

func applyChanges(files map[string]string, changes []change) error {
	for _, c := range changes {
		old, exists := files[c.Path]
		switch c.Op {
		case "write":
			files[c.Path] = *c.Content
		case "edit":
			if !exists {
				return fmt.Errorf("no such draft file: %s", c.Path)
			}
			needle := *c.OldString
			at := strings.Index(old, needle)
			if at < 0 || strings.Contains(old[at+1:], needle) {
				return fmt.Errorf("old_string must match exactly once in %s", c.Path)
			}
			if len(old)-len(needle)+len(*c.NewString) > maxFile {
				return fmt.Errorf("edit would make %s exceed its byte limit", c.Path)
			}
			files[c.Path] = old[:at] + *c.NewString + old[at+len(needle):]
		case "remove":
			if !exists {
				return fmt.Errorf("no such draft file: %s", c.Path)
			}
			delete(files, c.Path)
		}
	}
	return validateDraft(files)
}

func (r toolResult) findings() int {
	switch {
	case r.Results != nil:
		return len(*r.Results)
	case r.Images != nil:
		return len(*r.Images)
	case r.Matches != nil:
		return len(*r.Matches)
	case r.Issues != nil:
		return len(*r.Issues)
	default:
		return 0
	}
}

func webSources(results *[]WebResult) []WebResult {
	if results == nil {
		return nil
	}
	links := make([]WebResult, 0, len(*results))
	for _, result := range *results {
		links = append(links, WebResult{Title: result.Title, URL: result.URL})
	}
	return links
}

func stageTurn(ctx context.Context, current map[string]string, calls []ToolCall, tools runTools) (map[string]string, []Message, error) {
	ops := make([]draftOp, len(calls))
	files := make([]string, len(calls))
	for i, call := range calls {
		op, file, err := prepareTool(ctx, call, tools)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid %s tool arguments: %w", call.Name, err)
		}
		ops[i], files[i] = op, file
	}
	staged := cloneDraft(current)
	results := make([]toolResult, len(ops))
	for i, op := range ops {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if err := tools.activity(Activity{Tool: calls[i].Name, File: files[i], State: "start"}); err != nil {
			return nil, nil, err
		}
		result, err := op(staged)
		// Edits are reported as complete only after the draft commit succeeds.
		if calls[i].Name != "apply" || err != nil {
			state := "done"
			if err != nil || !result.OK {
				state = "failed"
			}
			if activityErr := tools.activity(Activity{Tool: calls[i].Name, File: files[i], State: state, Count: result.findings(), Sources: webSources(result.Results)}); activityErr != nil {
				return nil, nil, activityErr
			}
		}
		if err != nil {
			// Do not return reads or success receipts from the rolled-back snapshot.
			for j := range results {
				results[j] = toolResult{Error: "tool turn rolled back"}
			}
			results[i] = toolResult{Error: err.Error()}
			staged = current
			break
		}
		results[i] = result
	}
	messages := make([]Message, len(calls))
	for i, call := range calls {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		if err := e.Encode(results[i]); err != nil {
			return nil, nil, err
		}
		messages[i] = Message{Role: "tool", ToolCallID: call.ID, Content: strings.TrimSuffix(b.String(), "\n")}
	}
	return staged, messages, nil
}
