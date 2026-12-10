package draft

import (
	"strings"
	"testing"
)

func TestUpgradeProjectsPreservesValidSnapshots(t *testing.T) {
	const body = `<button data-cave-action="projects" type="button">Post or manage projects</button>
<!-- keep the columns independently editable -->
<div class="cards" data-cave-list="projects"></div><aside>Members</aside>`
	files := map[string]string{"index.html": body, "cave-projects.js/notes.txt": "keep"}
	if changed, err := UpgradeProjects(files); err != nil || !changed || files["cave-projects-2.js"] == "" ||
		!strings.Contains(files["index.html"], "<aside>Members</aside>") || files["cave-projects.js/notes.txt"] != "keep" {
		t.Fatalf("formatted starter with a conflicting path: changed=%v err=%v", changed, err)
	}
	files = map[string]string{"index.html": body, "other.txt": strings.Repeat("a", MaxBytes-len(body)-len("other.txtindex.html"))}
	if err := Validate(files); err != nil {
		t.Fatal(err)
	}
	if changed, err := UpgradeProjects(files); err == nil || changed || files["index.html"] != body || len(files) != 2 {
		t.Fatalf("oversize upgrade mutated files: changed=%v err=%v", changed, err)
	}
}

func TestStarterCommunityHasNoBuiltInBoard(t *testing.T) {
	files := map[string]string{"index.html": "<!doctype html><main>Keep this</main>"}
	if err := StarterCommunity(files); err != nil {
		t.Fatal(err)
	}
	html := files["index.html"]
	if !strings.Contains(html, `data-cave-canvas`) || !strings.Contains(html, `data-cave-field="about"`) ||
		strings.Contains(html, "projects") || files["boards.json"] != "" {
		t.Fatalf("unexpected default community canvas: %s", html)
	}
}

func TestUpgradeBody(t *testing.T) {
	const source = `<!doctype html><html><head><script>const tag = '</body>';</script></head><body><main id="original">Keep this</main></body></html>`
	files := map[string]string{"index.html": source, "cave-starter.css": "/* existing */", LayoutPath: `{"sections":["title","about","projects","canvas"],"background":"images/ABCDEFGHIJKLMNOPQRSTUVWXYZ.png","surfaces":{"projects":"glass"}}`}
	if err := UpgradeBody(files, "community"); err != nil {
		t.Fatal(err)
	}
	if changed, err := UpgradeProjects(files); err != nil || !changed {
		t.Fatalf("historical upgrade: changed=%v err=%v", changed, err)
	}
	html := files["index.html"]
	for _, want := range []string{`<script>const tag = '</body>';</script>`, `src="images/ABCDEFGHIJKLMNOPQRSTUVWXYZ.png"`, `data-surface="glass"`, `<main id="original">Keep this</main>`, `./.cave/data.js`, `./_cave-starter.css`} {
		if !strings.Contains(html, want) {
			t.Errorf("converted file missing %s: %s", want, html)
		}
	}
	if strings.Index(html, `data-project-board`) >= strings.Index(html, `data-cave-canvas`) ||
		files["cave-starter.css"] != "/* existing */" || files[LayoutPath] != "" {
		t.Fatal("section order, existing asset, or legacy layout conversion is wrong")
	}
}
