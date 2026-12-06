package preview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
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
	const asset = "images/AAAAAAAAAAAAAAAAAAAAAAAAAA.gif"
	const pixel = "R0lGODlhAQABAAAAACwAAAAAAQABAAA="
	gif, err := base64.StdEncoding.DecodeString(pixel)
	if err != nil {
		t.Fatal(err)
	}
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Referer() != "" || r.Header.Get("Cookie") != "" {
			t.Error("external image request carried a referrer or cookie")
		}
		if r.URL.Path != "/external.gif" {
			t.Errorf("unexpected request to external origin: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/gif")
		_, _ = w.Write(gif)
	}))
	defer cdn.Close()
	spki := sha256.Sum256(cdn.Certificate().RawSubjectPublicKeyInfo)
	index := `<!doctype html>
<link rel="stylesheet" href="./site.css">
<p id="result">waiting</p>
<img src="./` + asset + `">
<img src="data:image/gif;base64,` + pixel + `">
<img src="/outside.gif">
<img src="` + cdn.URL + `/external.gif">
<script src="` + cdn.URL + `/blocked.js"></script>
<script>window.inline = 'inline';</script>
<script src="./classic.js"></script>
<script type="module" src="./lib/main.js"></script>`
	const module = `import { marker } from './marker.js';
const node = document.getElementById('result');
addEventListener('load', () => {
  const widths = Array.from(document.images, img => img.naturalWidth).join(',');
  const result = [window.inline, window.classic, marker, window.origin, getComputedStyle(node).color, widths].join('|');
  node.textContent = result;
  if (parent !== window) parent.postMessage(result, '*');
});`
	const result = "inline|classic|module|null|rgb(0, 128, 128)|1,0,0,1"
	files := map[string]string{
		"index.html":    index,
		"site.css":      "p { color: teal; }",
		"classic.js":    "window.classic = 'classic';",
		"lib/main.js":   module,
		"lib/marker.js": "export const marker = 'module';",
	}
	ref := revisionRef{personalID, personalLive}
	source := &fakeSource{
		files: map[revisionRef]store.Revision{ref: {ID: personalLive, PageID: personalID, Files: files}},
		gifs:  map[revisionRef]map[string][]byte{ref: {asset: gif}},
	}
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
		if r.URL.Path == "/outside.gif" {
			t.Error("browser requested an image outside the revision scope")
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(gif)
			return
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
				"--no-default-browser-check", "--user-data-dir="+t.TempDir(), "--virtual-time-budget=3000",
				"--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(spki[:]), "--dump-dom", target)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil || !strings.Contains(string(out), `<p id="result">`+result+`</p>`) {
				t.Fatalf("browser did not produce the expected DOM: %v\n%s\n%s", err, out, stderr.String())
			}
		})
	}
}
