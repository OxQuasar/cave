package draft

import (
	"strings"
	"testing"
)

func TestUpgradeBody(t *testing.T) {
	const source = `<!doctype html><html><head><script>const tag = '</body>';</script></head><body><main id="original">Keep this</main></body></html>`
	files := map[string]string{"index.html": source, "cave-starter.css": "/* existing */", LayoutPath: `{"sections":["title","about","projects","canvas"],"background":"images/ABCDEFGHIJKLMNOPQRSTUVWXYZ.png","surfaces":{"projects":"glass"}}`}
	if err := UpgradeBody(files, "community"); err != nil {
		t.Fatal(err)
	}
	html := files["index.html"]
	for _, want := range []string{`<script>const tag = '</body>';</script>`, `src="images/ABCDEFGHIJKLMNOPQRSTUVWXYZ.png"`, `data-surface="glass"`, `<main id="original">Keep this</main>`, `./.cave/data.js`, `./_cave-starter.css`} {
		if !strings.Contains(html, want) {
			t.Errorf("converted file missing %s: %s", want, html)
		}
	}
	if strings.Index(html, `data-cave-list="projects"`) >= strings.Index(html, `data-cave-canvas`) ||
		files["cave-starter.css"] != "/* existing */" || files[LayoutPath] != "" {
		t.Fatal("section order, existing asset, or legacy layout conversion is wrong")
	}
}
