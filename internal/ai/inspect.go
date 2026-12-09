package ai

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/OxQuasar/cave/internal/draft"
	"golang.org/x/net/html"
)

const maxFindings = 20

type draftMatch struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

func findDraft(files map[string]string, needle, prefix string) toolResult {
	matches := make([]draftMatch, 0)
	for _, name := range sortedPaths(files) {
		if prefix != "" && !strings.HasPrefix(name, prefix) {
			continue
		}
		lineNumber := 0
		for line := range strings.SplitSeq(files[name], "\n") {
			lineNumber++
			at := strings.Index(line, needle)
			if at < 0 {
				continue
			}
			if len(matches) == maxFindings {
				return toolResult{OK: true, Matches: &matches, Truncated: true}
			}
			matches = append(matches, draftMatch{name, lineNumber, shortText(line[at:], 240)})
		}
	}
	return toolResult{OK: true, Matches: &matches}
}

func sortedPaths(files map[string]string) []string {
	paths := make([]string, 0, len(files))
	for name := range files {
		paths = append(paths, name)
	}
	slices.Sort(paths)
	return paths
}

type previewIssue struct {
	Path      string `json:"path"`
	Reference string `json:"reference"`
	Problem   string `json:"problem"`
}

// Best-effort recognition of ordinary CSS url(...) and quoted @import.
// This is intentionally not a browser or full CSS / JavaScript analyzer.
var cssRef = regexp.MustCompile(`(?is)(@import\s+)?url\(\s*(?:"([^"]*)"|'([^']*)'|([^\s)'"\\]+))\s*\)|@import\s+["']([^"']+)["']`)

func checkPreview(files map[string]string, images []string) toolResult {
	issues := make([]previewIssue, 0)
	seen := map[previewIssue]bool{}
	truncated := false
	issue := func(name, ref, problem string) {
		i := previewIssue{name, shortText(ref, 240), problem}
		if seen[i] {
			return
		}
		if len(issues) == maxFindings {
			truncated = true
			return
		}
		seen[i] = true
		issues = append(issues, i)
	}
	if _, ok := files["index.html"]; !ok {
		issue("index.html", "", "missing entry page")
	}
	check := func(name, ref, kind string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || strings.HasPrefix(ref, "#") {
			return
		}
		u, err := url.Parse(ref)
		if err == nil && kind == "link" && (u.Scheme == "mailto" || u.Scheme == "tel") {
			return
		}
		if err != nil || u.User != nil || u.Opaque != "" {
			issue(name, ref, "invalid or unsupported URL")
			return
		}
		if u.IsAbs() || u.Host != "" {
			if (kind == "link" && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "")) ||
				(kind == "image" && u.Scheme == "https") {
				return // External links and HTTPS images are not fetched or verified.
			}
			issue(name, ref, "external resource is not allowed in Cave preview")
			return
		}
		if u.Path == "" {
			return
		}
		if strings.HasPrefix(u.Path, "/") || strings.Contains(u.Path, "\\") {
			issue(name, ref, "use a relative URL within the preview")
			return
		}
		// Walk the relative path before normalizing so an escape followed by
		// re-entry cannot be confused with an in-scope asset.
		depth := strings.Count(name, "/")
		for _, part := range strings.Split(u.Path, "/") {
			switch part {
			case "", ".":
			case "..":
				depth--
			default:
				depth++
			}
			if depth < 0 {
				issue(name, ref, "reference leaves the preview directory")
				return
			}
		}
		resolved := path.Join(path.Dir(name), u.Path)
		rootLink := resolved == "." && kind == "link"
		if rootLink {
			resolved = "index.html"
		}
		if kind == "script" && (resolved == draft.StorageScriptPath || resolved == draft.DataScriptPath) && u.RawPath == "" && !strings.HasSuffix(u.Path, "/") {
			return // Cave serves these helpers inside each authorized preview.
		}
		_, exists := files[resolved]
		switch kind {
		case "image":
			exists = slices.Contains(images, resolved)
		case "script":
			exists = exists && path.Ext(resolved) == ".js"
		case "style":
			exists = exists && path.Ext(resolved) == ".css"
		case "link":
			exists = exists || slices.Contains(images, resolved)
		}
		if !exists || u.RawPath != "" || (strings.HasSuffix(u.Path, "/") && !rootLink) {
			issue(name, ref, "local target is missing or cannot be served")
		}
	}
	const maxCSSRefs = 5000
	cssRefs := 0
	checkCSS := func(name, text string) {
		for !truncated {
			m := cssRef.FindStringSubmatchIndex(text)
			if m == nil {
				return
			}
			if cssRefs == maxCSSRefs {
				truncated = true
				return
			}
			cssRefs++
			kind := "image"
			if m[2] >= 0 || m[10] >= 0 {
				kind = "style"
			}
			for i := 4; i < len(m); i += 2 {
				if m[i] >= 0 { // Only one URL capture participates.
					check(name, text[m[i]:m[i+1]], kind)
					break
				}
			}
			text = text[m[1]:]
		}
	}
	for _, name := range sortedPaths(files) {
		switch path.Ext(name) {
		case ".css":
			checkCSS(name, files[name])
		case ".html":
			z := html.NewTokenizer(strings.NewReader(files[name]))
			inStyle := false
		parse:
			for !truncated {
				switch z.Next() {
				case html.ErrorToken:
					break parse
				case html.TextToken:
					if inStyle {
						checkCSS(name, string(z.Text()))
					}
				case html.EndTagToken:
					tag, _ := z.TagName()
					if string(tag) == "style" {
						inStyle = false
					}
				case html.StartTagToken, html.SelfClosingTagToken:
					t := z.Token()
					inStyle = t.Data == "style"
					a := map[string]string{}
					for _, attr := range t.Attr {
						a[attr.Key] = attr.Val
					}
					checkCSS(name, a["style"])
					switch t.Data {
					case "a", "area":
						check(name, a["href"], "link")
					case "img":
						check(name, a["src"], "image")
					case "script":
						check(name, a["src"], "script")
					case "link":
						if slices.Contains(strings.Fields(strings.ToLower(a["rel"])), "stylesheet") {
							check(name, a["href"], "style")
						}
					}
				}
			}
		}
		if truncated {
			break
		}
	}
	return toolResult{OK: true, Issues: &issues, Truncated: truncated}
}
