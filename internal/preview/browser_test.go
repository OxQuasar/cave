package preview

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

// Run with CAVE_PREVIEW_BROWSER=chromium go test ./internal/preview -run TestBrowserScripts.
func TestBrowserScripts(t *testing.T) {
	browser := os.Getenv("CAVE_PREVIEW_BROWSER")
	if browser == "" {
		t.Skip("set CAVE_PREVIEW_BROWSER to a Chromium executable for the browser smoke test")
	}

	// A plain generated page exercises inline JS, external classic JS, CSS,
	// relative ES module imports, and the serialization of the sandbox origin.
	const index = `<!doctype html>
<link rel="stylesheet" href="./site.css">
<p id="result">waiting</p>
<script>window.inline = 'inline';</script>
<script src="./classic.js"></script>
<script type="module" src="./lib/main.js"></script>`
	const module = `import { marker } from './marker.js';
const node = document.getElementById('result');
const result = [window.inline, window.classic, marker, window.origin, getComputedStyle(node).color].join('|');
node.textContent = result;
if (parent !== window) parent.postMessage(result, '*');`
	const result = "inline|classic|module|null|rgb(0, 128, 128)"
	files := map[string]string{
		"index.html":    index,
		"site.css":      "p { color: teal; }",
		"classic.js":    "window.classic = 'classic';",
		"lib/main.js":   module,
		"lib/marker.js": "export const marker = 'module';",
	}
	source := &fakeSource{files: map[revisionRef]store.Revision{
		{personalID, personalLive}: {ID: personalLive, PageID: personalID, Files: files},
	}}
	var link string
	var grantPage http.Handler
	var mu sync.Mutex
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		http.SetCookie(w, &http.Cookie{Name: "app_session", Value: "demo", Path: "/"})
		fmt.Fprintf(w, `<!doctype html><p id="result">waiting</p>
<script>addEventListener('message', (ev) => {
  if (ev.source === document.querySelector('iframe').contentWindow && ev.origin === 'null') {
    document.getElementById('result').textContent = ev.data;
  }
});</script>
<iframe sandbox="allow-scripts" referrerpolicy="no-referrer" src="%s"></iframe>`, link)
	}))
	defer app.Close()
	preview := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Referer() != "" || r.Header.Get("Cookie") != "" {
			t.Error("preview request carried a referrer or cookie")
		}
		grantPage.ServeHTTP(w, r)
	}))
	defer preview.Close()
	appURL := strings.Replace(app.URL, "127.0.0.1", "localhost", 1)
	s, err := New(source, appURL, preview.URL, bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	grantPage, link = s, s.Link(personalID, personalLive)
	mu.Unlock()

	for name, target := range map[string]string{"direct": link, "iframe": appURL} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, browser, "--headless", "--disable-background-networking", "--no-first-run",
				"--no-default-browser-check", "--user-data-dir="+t.TempDir(), "--virtual-time-budget=3000", "--dump-dom", target)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil || !strings.Contains(string(out), `<p id="result">`+result+`</p>`) {
				t.Fatalf("browser did not produce the expected DOM: %v\n%s\n%s", err, out, stderr.String())
			}
		})
	}
}
