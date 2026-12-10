package draft

import (
	"html"
	"io"
	"strconv"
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
	return renderStarterBody(files, kind, layout)
}

func renderStarterBody(files map[string]string, kind string, layout Layout) error {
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

// StarterCommunity adds the editable UI for newly created shared pages.
func StarterCommunity(files map[string]string) error {
	return renderStarterBody(files, "community", Layout{Sections: []string{"title", "about", "canvas"}, Spacing: "normal"})
}

// UpgradeProjects replaces the old adjacent launcher/feed controls without
// reserializing the rest of the document or modifying an invalid snapshot.
func UpgradeProjects(files map[string]string) (bool, error) {
	body := files["index.html"]
	from, to := projectOffsets(body)
	if from == to {
		return false, nil
	}
	used := map[string]bool{}
	for file := range files {
		root, _, _ := strings.Cut(file, "/")
		used[root] = true
	}
	name := "cave-projects"
	for i := 2; used[name+".css"] || used[name+".js"]; i++ {
		name = "cave-projects-" + strconv.Itoa(i)
	}
	original := body
	body = body[:from] + projectsHTML + body[to:]
	head, start, end := bodyOffsets(body)
	if head < 0 {
		head = start
	}
	files["index.html"] = body[:head] + `<link rel="stylesheet" href="./` + name + `.css">` + body[head:end] +
		`<script defer src="./` + name + `.js"></script>` + body[end:]
	files[name+".css"], files[name+".js"] = projectsCSS, projectsJS
	if err := Validate(files); err != nil {
		files["index.html"] = original
		delete(files, name+".css")
		delete(files, name+".js")
		return false, err
	}
	return true, nil
}

func projectOffsets(body string) (int, int) {
	if !strings.Contains(body, "data-cave-action") || strings.Contains(body, "data-project-board") {
		return 0, 0
	}
	t := htmlscan.NewTokenizer(strings.NewReader(body))
	var pos, from, step int
	for kind := t.Next(); kind != htmlscan.ErrorToken; kind = t.Next() {
		raw, at := t.Raw(), pos
		pos += len(raw)
		if kind == htmlscan.CommentToken || kind == htmlscan.TextToken && (step == 1 || strings.TrimSpace(string(raw)) == "") {
			continue
		}
		if kind == htmlscan.StartTagToken || kind == htmlscan.EndTagToken {
			tag, more := t.TagName()
			name := string(tag)
			if kind == htmlscan.EndTagToken {
				if step == 3 && name == "div" {
					return from, pos
				}
				if step == 1 && name == "button" {
					step = 2
					continue
				}
			} else {
				for more {
					var key, value []byte
					key, value, more = t.TagAttr()
					if name == "button" && string(key) == "data-cave-action" && string(value) == "projects" {
						from, step = at, 1
						break
					}
					if step == 2 && name == "div" && string(key) == "data-cave-list" && string(value) == "projects" {
						step = 3
						break
					}
				}
				if (name == "button" && step == 1 && from == at) || (name == "div" && step == 3) {
					continue
				}
			}
		}
		step = 0
	}
	return 0, 0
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
