package web

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
)

type fitPreviewSource struct{ languagePreviewSource }

const fitFixture = `<!doctype html><style>
  * { box-sizing: border-box; } body { margin: 0; } main { min-height: 100vh; }
  article { height: 66000px; display: flex; flex-direction: column; justify-content: space-between; }
</style><main><details><summary>Shelf</summary><article><p>Beginning</p><a id="end" href="./short.html">End</a></article></details></main>
<script>
addEventListener('message', event => {
  if (event.data === 'read-size') parent.postMessage({kind:'size', content:document.documentElement.scrollHeight, viewport:innerHeight, open:document.querySelector('details').open, ready:document.readyState}, '*');
  if (event.data === 'toggle-shelf') {
    const summary = document.querySelector('summary');
    summary.focus(); summary.click();
  }
  if (event.data === 'next') document.querySelector('#end').click();
  if (event.data === 'unfitted') location.href = './unfitted.html';
});
</script>`

func (s fitPreviewSource) Revision(_ context.Context, pageID, revisionID string) (store.Revision, error) {
	return store.Revision{ID: revisionID, PageID: pageID, Files: map[string]string{
		"index.html": fitFixture, "short.html": `<!doctype html><p>Short companion page</p>`,
		"slow.html":     strings.Replace(fitFixture, "<main>", `<img src="./images/held-image.png" width="1" height="1" style="position:absolute"><main>`, 1),
		"unfitted.html": `<!doctype html><article style="height: 2000px">Standalone content</article>`,
		"burst.html": `<!doctype html><style>body { margin:0 }</style><article style="height:1400px">Changing content</article>
<script>
let finished = false;
addEventListener('message', async event => {
  if (event.data === 'read-size') parent.postMessage({kind:'size', content:document.documentElement.scrollHeight, viewport:innerHeight, finished}, '*');
  if (event.data !== 'resize-burst') return;
  const article = document.querySelector('article');
  for (let i = 1; i <= 18; i++) {
    article.style.height = (1400 + i * 100) + 'px';
    await new Promise(resolve => setTimeout(resolve, 48));
  }
  finished = true;
});
</script>`,
		"growing.html": `<!doctype html><style>body { margin:0; min-height:calc(100vh + 1px) }</style>`,
		"alternating.html": `<!doctype html><style>
			body { margin:0; min-height:1500px } @media (min-height:1000px) { body { min-height:900px } }
		</style>`,
	}}, nil
}

func TestBrowserPublishedPageFit(t *testing.T) {
	browser := os.Getenv("CAVE_PREVIEW_BROWSER")
	if browser == "" {
		t.Skip("set CAVE_PREVIEW_BROWSER to a Chromium executable")
	}
	appServer, previewServer := httptest.NewUnstartedServer(nil), httptest.NewUnstartedServer(nil)
	defer appServer.Close()
	defer previewServer.Close()
	appOrigin := "http://" + strings.Replace(appServer.Listener.Addr().String(), "127.0.0.1", "localhost", 1)
	previewOrigin := "http://" + previewServer.Listener.Addr().String()
	page := store.Page{ID: "20c4a669-350a-46ac-a435-16fd591d73b5", LiveID: "960af53a-7232-4133-a973-7f6fe40aff40", Kind: "shared", Slug: "example"}
	pv, err := preview.New(fitPreviewSource{languagePreviewSource{page: page}}, appOrigin, previewOrigin, bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	live := previewOrigin + "/live/example/" + page.LiveID + "/"
	livePath := strings.TrimPrefix(live, previewOrigin)
	releaseImage := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseImage) }) }
	defer release()
	previewServer.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case livePath + "images/held-image.png":
			select {
			case <-releaseImage:
				http.NotFound(w, r)
			case <-r.Context().Done():
			}
			return
		case livePath + "unfitted.html":
			// Simulate navigation to a document without the fitting script.
			r.Header.Del("Sec-Fetch-Dest")
		}
		pv.ServeHTTP(w, r)
	})
	previewServer.Start()
	for _, tt := range []struct {
		destination string
		fitted      bool
	}{{"document", false}, {"iframe", true}} {
		r := httptest.NewRequest("GET", strings.TrimPrefix(live, previewOrigin), nil)
		r.Host = previewServer.Listener.Addr().String()
		r.Header.Set("Sec-Fetch-Dest", tt.destination)
		w := httptest.NewRecorder()
		pv.ServeHTTP(w, r)
		if w.Code != 200 || strings.Contains(w.Body.String(), "cave:fit-preview") != tt.fitted ||
			(!tt.fitted && w.Body.String() != fitFixture) || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox allow-scripts;") {
			t.Fatalf("unexpected %s preview response", tt.destination)
		}
	}

	a := &app{config: Config{AppURL: appOrigin, PreviewURL: previewOrigin, Log: slog.Default()}}
	if err := a.configure(); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	results := make(chan string, 1)
	mux.HandleFunc("GET /fit-result", func(w http.ResponseWriter, r *http.Request) {
		select {
		case results <- r.URL.Query().Get("result"):
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /release-fit-image", func(w http.ResponseWriter, _ *http.Request) {
		release()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /static/{asset...}", a.static)
	mux.HandleFunc("GET /test.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(`
const slow = location.pathname === '/slow';
addEventListener(slow ? 'DOMContentLoaded' : 'load', async () => {
  const frame = document.querySelector('iframe');
  const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
  const call = data => frame.contentWindow.postMessage(data, '*');
  let size;
  addEventListener('message', event => {
    if (event.source === frame.contentWindow && event.data?.kind === 'size') size = event.data;
  });
  const wait = async predicate => {
    for (let i = 0; i < 45; i++) {
      call('read-size'); await sleep(35);
      if (predicate()) return true;
    }
    return false;
  };
  const mark = result => fetch('/fit-result?result=' + encodeURIComponent(result));
  const base = frame.clientHeight;
  const property = () => frame.style.getPropertyValue('--cave-preview-height');
  if (location.pathname === '/growing' || location.pathname === '/alternating') {
    if (!await wait(property)) return mark('never tried to fit');
    if (!await wait(() => !property() && frame.clientHeight === base)) return mark('failed to fall back: ' + property());
    // Permit at most one automatic retry while the layout is still unstable.
    let refits = 0, fitted = false;
    const observer = new MutationObserver(() => {
      if (property() && !fitted) refits++;
      fitted = !!property();
    });
    observer.observe(frame, {attributeFilter: ['style']});
    await sleep(3000);
    observer.disconnect();
    return mark(!property() && refits <= 1 ? 'fallback' : 'did not stay in fallback: ' + refits);
  }
  if (location.pathname === '/burst') {
    if (!await wait(() => size?.viewport === 1400)) return mark('burst fixture did not fit initially');
    // Begin in a fresh resize-rate window instead of straddling a boundary.
    await sleep(1050);
    const updates = [];
    const observer = new MutationObserver(() => updates.push([Math.round(performance.now()), property()]));
    observer.observe(frame, {attributeFilter: ['style']});
    call('resize-burst');
    const paused = await wait(() => !property());
    observer.disconnect();
    if (!paused) return mark('burst did not trip the resize guard: ' + JSON.stringify({size, updates}));
    if (!await wait(() => size?.finished)) return mark('burst did not finish');
    if (!await wait(() => size?.viewport === 3200 && size.content === 3200)) return mark('fit did not recover: ' + JSON.stringify(size));
    return mark('one-scroll');
  }
  if (slow && !await wait(() => size?.ready === 'interactive')) return mark('image was not held');
  call('toggle-shelf');
  if (location.pathname === '/fallback') {
    return mark(await wait(() => size?.content > 66000 && frame.clientHeight < 1500) ? 'fallback' : 'fallback failed');
  }
  const fitsShelf = () => size?.open && size.viewport >= 66000 && size.content <= frame.clientHeight;
  if (!await wait(fitsShelf)) return mark('expand failed ' + JSON.stringify(size));
  call('toggle-shelf');
  if (!await wait(() => !size?.open && frame.clientHeight < Math.max(1200, base + 50))) return mark('collapse failed ' + frame.clientHeight + ' ' + JSON.stringify(size));
  call('toggle-shelf');
  if (!await wait(fitsShelf)) return mark('reopen failed');
  if (slow) {
    if (size.ready !== 'interactive') return mark('shelf did not fit before load');
    let dropped = false;
    const observer = new MutationObserver(() => { if (frame.clientHeight < 66000) dropped = true; });
    observer.observe(frame, {attributeFilter: ['style']});
    await fetch('/release-fit-image', {method: 'POST'});
    if (!await wait(() => size?.ready === 'complete' && fitsShelf())) return mark('shelf did not fit after load');
    await sleep(600);
    observer.disconnect();
    if (dropped || frame.clientHeight < 66000) return mark('load interrupted fit');
    call('unfitted');
    if (!await wait(() => frame.clientHeight < 1200)) return mark('unfitted navigation kept stale height');
    return mark('one-scroll');
  }
  call('next');
  if (!await wait(() => frame.clientHeight < 1200)) return mark('navigation failed');
  mark('one-scroll');
});`))
	})
	mux.HandleFunc("GET /{screen}", func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		canvas, screen := live, r.PathValue("screen")
		if screen == "growing" || screen == "alternating" || screen == "slow" || screen == "burst" {
			canvas += screen + ".html"
		}
		a.render(bufferResponse{w, &body}, r, http.StatusOK, "board", view{Data: boardView{Page: page, LiveURL: canvas}})
		html := bytes.Replace(body.Bytes(), []byte("</head>"), []byte(`<script src="/test.js"></script></head>`), 1)
		if screen == "fallback" {
			// Same preview but no receiving shell: the content must still scroll.
			html = bytes.Replace(html, []byte(`<script src="/static/page-fit.js"></script>`), nil, 1)
		}
		_, _ = w.Write(html)
	})
	appServer.Config.Handler = a.protect(mux)
	appServer.Start()

	for _, tt := range []struct{ name, screen, viewport, result string }{
		{"desktop", "board", "1280,800", "one-scroll"},
		{"narrow", "board", "390,844", "one-scroll"},
		{"slow-image", "slow", "1280,800", "one-scroll"},
		{"burst-recovery", "burst", "1280,800", "one-scroll"},
		{"no-helper", "fallback", "390,844", "fallback"},
		{"viewport-growth", "growing", "1280,800", "fallback"},
		{"viewport-oscillation", "alternating", "1280,800", "fallback"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, browser, "--headless", "--disable-background-networking", "--no-first-run",
				"--no-default-browser-check", "--user-data-dir="+t.TempDir(), "--window-size="+tt.viewport,
				appOrigin+"/"+tt.screen)
			var logs bytes.Buffer
			cmd.Stdout, cmd.Stderr = &logs, &logs
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			// Use real time: virtual-time DOM dumps can advance past the
			// cross-process iframe layout and resize events being tested.
			select {
			case result := <-results:
				cancel()
				<-done
				if result != tt.result {
					t.Fatalf("expected %q, got %q", tt.result, result)
				}
			case err := <-done:
				t.Fatalf("browser did not report a result (%v): %s", err, &logs)
			}
		})
	}
}
