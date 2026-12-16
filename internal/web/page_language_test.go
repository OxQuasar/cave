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
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
)

type languagePreviewSource struct {
	preview.Source // Only page metadata and the requested snapshot are needed.
	page           store.Page
}

func (s languagePreviewSource) GetPageBySlug(_ context.Context, _ string) (store.Page, error) {
	return s.page, nil
}

func (s languagePreviewSource) Revision(_ context.Context, pageID, revisionID string) (store.Revision, error) {
	return store.Revision{ID: revisionID, PageID: pageID, Files: map[string]string{"index.html": `<!doctype html>
<p id="copy">waiting</p>
<script src="./.cave/data.js"></script>
<script>
(async () => {
    const lang = await cave.getLanguage();
    const text = (lang === 'zh-CN' ? '浏览项目' : 'Browse projects') + '|' + lang + '|' + navigator.language;
    document.getElementById('copy').textContent = text;
    if (parent !== window) parent.postMessage(text, '*');
})();
</script>`}}, nil
}

func TestBrowserPageLanguage(t *testing.T) {
	browser := os.Getenv("CAVE_PREVIEW_BROWSER")
	if browser == "" {
		t.Skip("set CAVE_PREVIEW_BROWSER to a Chromium executable")
	}
	appServer, previewServer := httptest.NewUnstartedServer(nil), httptest.NewUnstartedServer(nil)
	defer appServer.Close()
	defer previewServer.Close()
	appOrigin := "http://" + strings.Replace(appServer.Listener.Addr().String(), "127.0.0.1", "localhost", 1)
	previewOrigin := "http://" + previewServer.Listener.Addr().String()
	page := store.Page{
		ID: "20c4a669-350a-46ac-a435-16fd591d73b5", LiveID: "960af53a-7232-4133-a973-7f6fe40aff40",
		Title: "Community", Kind: "shared", Slug: "example",
	}
	pv, err := preview.New(languagePreviewSource{page: page}, appOrigin, previewOrigin, bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	previewServer.Config.Handler = pv
	previewServer.Start()
	live := previewOrigin + "/live/example/"
	pinned := pv.Link(page.ID, page.LiveID)
	a := &app{config: Config{AppURL: appOrigin, PreviewURL: previewOrigin, Log: slog.Default()}}
	if err := a.configure(); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /static/{asset...}", a.static)
	mux.HandleFunc("GET /static/language-result.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(`addEventListener('message', event => {
    const frame = document.querySelector('iframe[data-cave-preview]');
    if (frame && frame.contentWindow === event.source && event.origin === 'null') {
        document.body.dataset.languageResult = event.data;
    }
});
addEventListener('DOMContentLoaded', () => {
    const record = (result) => { document.body.dataset.subpageNav = result; };
    const crumb = document.querySelector('.subpage-trail a');
    const index = document.querySelector('nav.subpage-index details');
    if (!crumb || !index || index.open) return record('missing or initially open');
    const summary = index.querySelector('summary');
    const drawer = index.querySelector('.subpage-index-drawer');
    const child = drawer.querySelector('.subpage-children a[data-cave-page-link]');
    crumb.focus();
    if (document.activeElement !== crumb) return record('breadcrumb unreachable');
    summary.focus();
    child.focus();
    if (document.activeElement !== summary) return record('summary unreachable or closed link focusable');
    summary.scrollIntoView({block: 'end'});
    const bar = summary.getBoundingClientRect();
    const canvas = document.querySelector('.community-preview').getBoundingClientRect();
    if (bar.top < canvas.bottom || bar.bottom > innerHeight + 1) return record('bar mispositioned: '+[bar.top, canvas.bottom, bar.bottom, innerHeight]);
    summary.click();
    if (!index.open || !child.getBoundingClientRect().height) return record('index did not open');
    const panel = drawer.getBoundingClientRect();
    if (panel.top >= bar.top || panel.height > innerHeight * 0.5) return record('drawer mispositioned: '+[panel.top, bar.top, panel.height]);
    child.focus();
    if (document.activeElement !== child || document.documentElement.scrollWidth > innerWidth) return record('open link unreachable or horizontal overflow');
    summary.focus();
    summary.click();
    child.focus();
    record(!index.open && document.activeElement === summary ? 'focusable-and-fits' : 'index did not close');
});`))
	})
	for screen, v := range map[string]view{
		"board": {Title: page.Title, Data: boardView{Page: page, LiveURL: live}},
		"subpage": {Title: page.Title, Data: boardView{Page: page, LiveURL: live,
			Ancestors: []communityLink{{Title: "古书馆", Path: "/shared/library"}, {Title: "古代中国", Path: "/shared/library/p/china"}},
			Children:  []communityLink{{Title: "子页面", Path: "/shared/library/p/next"}}}},
		// Set a contradictory preview URL too, so the standalone default
		// cannot accidentally satisfy the embedded English assertion.
		"review": {Data: reviewView{Page: page, PreviewURL: pinned + "?lang=zh-CN"}},
	} {
		name := screen
		if name == "subpage" {
			name = "board" // Subpages use the same trusted canvas shell.
		}
		mux.HandleFunc("GET /"+screen, func(w http.ResponseWriter, r *http.Request) {
			var body bytes.Buffer
			a.render(bufferResponse{w, &body}, r, http.StatusOK, name, v)
			_, _ = w.Write(bytes.Replace(body.Bytes(), []byte("</head>"), []byte(`<script src="/static/language-result.js"></script></head>`), 1))
		})
	}
	appServer.Config.Handler = a.protect(mux)
	appServer.Start()

	for _, tt := range []struct{ name, target, browserLang, copy string }{
		{"published-in-Cave", appOrigin + "/board?lang=zh-CN", "en-US", `data-language-result="浏览项目|zh-CN|en-US"`},
		{"subpage-in-Cave", appOrigin + "/subpage?lang=zh-CN", "en-US", `data-language-result="浏览项目|zh-CN|en-US"`},
		{"proposal-in-Cave", appOrigin + "/review?lang=en", "zh-CN", `data-language-result="Browse projects|en|zh-CN"`},
		{"standalone-explicit", pinned + "?lang=zh-CN", "en-US", `<p id="copy">浏览项目|zh-CN|en-US</p>`},
		{"standalone-default", live, "zh-CN", `<p id="copy">Browse projects|en|zh-CN</p>`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			result, err := exec.CommandContext(ctx, browser, "--headless", "--disable-background-networking", "--no-first-run",
				"--no-default-browser-check", "--user-data-dir="+t.TempDir(), "--accept-lang="+tt.browserLang,
				"--window-size=390,844", "--virtual-time-budget=3000", "--dump-dom", tt.target).CombinedOutput()
			if err != nil || !bytes.Contains(result, []byte(tt.copy)) {
				t.Fatalf("browser result missing %q: %v\n%s", tt.copy, err, result)
			}
			if tt.name == "subpage-in-Cave" {
				_, resultAttr, _ := strings.Cut(string(result), `data-subpage-nav="`)
				indexResult, _, _ := strings.Cut(resultAttr, `"`)
				if indexResult != "focusable-and-fits" {
					t.Fatalf("narrow Index layout and focus check: %q", indexResult)
				}
			}
		})
	}
}

type bufferResponse struct {
	http.ResponseWriter
	body *bytes.Buffer
}

func (w bufferResponse) Write(p []byte) (int, error) { return w.body.Write(p) }
