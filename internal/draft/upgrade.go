package draft

import (
	"html"
	"io"
	"strings"

	htmlscan "golang.org/x/net/html"
)

// UpgradeBody translates the old Cave-owned presentation into ordinary draft
// files. It preserves the original document's scripts, asset paths, and body.
func UpgradeBody(files map[string]string, kind string) error {
	layout, err := PageLayout(files)
	if err != nil {
		return err
	}
	name := func(ext string) string {
		p := "cave-starter" + ext
		for {
			if _, exists := files[p]; !exists {
				return p
			}
			p = "_" + p
		}
	}
	css, js := name(".css"), name(".js")
	var before, after strings.Builder
	if kind == "community" {
		before.WriteString(`<div class="cave-starter" data-spacing="` + layout.Spacing + `">`)
		if layout.Background != "" {
			before.WriteString(`<img class="cave-starter-background" alt="" src="` + html.EscapeString(layout.Background) + `" style="object-position:center ` + layout.Position + `">`)
		}
		part := &before
		for _, section := range layout.Sections {
			part.WriteString(`<section class="cave-starter-part" data-surface="` + layout.Surfaces[section] + `"`)
			if section == "canvas" {
				part.WriteString(` data-cave-canvas`)
			}
			part.WriteString(`>`)
			switch section {
			case "title":
				part.WriteString(`<header><h1 data-cave-field="title"></h1></header></section>`)
			case "about":
				part.WriteString(`<p data-cave-field="about"></p></section>`)
			case "projects":
				part.WriteString(`<h2 data-cave-label="projects">Project board</h2><button type="button" data-cave-action="projects">Post or manage projects</button><div data-cave-list="projects"></div></section>`)
			case "canvas":
				part = &after
				part.WriteString(`</section>`)
			}
		}
		after.WriteString(`</div>`)
	} else if kind == "personal" {
		before.WriteString(`<section class="cave-starter-part cave-starter-profile"><h1 data-cave-field="alias"></h1><div data-cave-field="about"></div><ul data-cave-list="bookmarks"></ul></section>`)
	} else if kind == "forum" {
		after.WriteString(`<section class="cave-starter-part"><h2 data-cave-label="forum">Forum posts</h2><button type="button" data-cave-action="forum">Post or browse discussions</button><div data-cave-list="forum-posts"></div></section>`)
	}
	after.WriteString(`<script src="./.cave/data.js"></script><script src="./` + js + `"></script>`)
	style := `<link rel="stylesheet" href="./` + css + `">`
	body := files["index.html"]
	head, start, end := bodyOffsets(body)
	if head < 0 {
		head = start
	}
	files["index.html"] = body[:head] + style + body[head:start] + before.String() + body[start:end] + after.String() + body[end:]
	delete(files, LayoutPath)
	files[css], files[js] = starterCSS, starterJS
	return Validate(files)
}

// Offsets deliberately avoid serializing the HTML: changing script contents or
// reparenting DOM nodes with an HTML pretty-printer can break existing pages.
func bodyOffsets(src string) (head, start, end int) {
	head, start, end = -1, -1, len(src)
	t := htmlscan.NewTokenizer(strings.NewReader(src))
	pos, raw := 0, ""
	for {
		kind := t.Next()
		if kind == htmlscan.ErrorToken {
			if t.Err() == io.EOF && start < 0 {
				start = end
			}
			return head, min(end, max(0, start)), end
		}
		at := pos
		pos += len(t.Raw())
		switch kind {
		case htmlscan.StartTagToken, htmlscan.SelfClosingTagToken:
			name, _ := t.TagName()
			switch string(name) {
			case "body":
				if start < 0 {
					start = pos
					if head < 0 {
						head = at
					}
				}
			case "html", "head", "meta", "link", "base":
			case "script", "style", "title":
				raw = string(name)
			default:
				if start < 0 {
					start = at
				}
			}
		case htmlscan.EndTagToken:
			name, _ := t.TagName()
			switch string(name) {
			case "head":
				if start < 0 {
					head = at
				}
			case "body", "html":
				if end == len(src) {
					end = at
				}
				if start < 0 {
					start = end
				}
			default:
				if string(name) == raw {
					raw = ""
				}
			}
		case htmlscan.TextToken:
			if start < 0 && raw == "" && strings.TrimSpace(string(t.Raw())) != "" {
				start = at
			}
		}
	}
}
