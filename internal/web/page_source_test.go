package web

import (
	"archive/zip"
	"bytes"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestDownloadPageSourcePostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const origin = "https://cave.example"
	if err := st.Seed(ctx, ""); err != nil {
		t.Fatal(err)
	}
	h := New(st, Config{AppURL: origin, PreviewURL: "https://preview.example"})
	member := func(alias string) (string, string) {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		u, err := openFixtureSession(ctx, st, alias+"@cave.test", hash, time.Now().UTC().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := submitFixtureEntry(ctx, st, u.ID, alias, "Source fixture", "en", store.EntryOptions{}); err != nil {
			t.Fatal(err)
		}
		return cookie, u.ID
	}
	ownerCookie, ownerID := member("owner")
	guestCookie, _ := member("visitor")
	p, err := st.PersonalPage(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	request := func(path, cookie string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, origin+path, nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("GET %s: status %d, want %d, body %.200s", path, w.Code, status, w.Body.String())
		}
		return w
	}
	archive := func(path, cookie, filename string, want map[string]string) {
		t.Helper()
		w := request(path, cookie, 200)
		disposition, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
		if err != nil || disposition != "attachment" || params["filename"] != filename ||
			w.Header().Get("Content-Type") != "application/zip" || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("unexpected download headers: %v", w.Header())
		}
		data := w.Body.Bytes()
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		got := make(map[string]string, len(z.File))
		for _, file := range z.File {
			r, err := file.Open()
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(r)
			r.Close()
			if err != nil {
				t.Fatal(err)
			}
			got[file.Name] = string(body)
		}
		if len(z.File) != len(want) || !maps.Equal(got, want) {
			t.Fatalf("incorrect ZIP contents for %s (%d files, want %d)", path, len(z.File), len(want))
		}
	}
	getDraft := func(pageID, uid string) store.Draft {
		t.Helper()
		d, err := st.GetDraft(ctx, pageID, uid)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	commit := func(pageID, uid string, files map[string]string) store.Draft {
		t.Helper()
		if _, err := st.CommitAIEdit(ctx, getDraft(pageID, uid), files, true); err != nil {
			t.Fatal(err)
		}
		return getDraft(pageID, uid)
	}
	findLink := func(path, token, target string) {
		t.Helper()
		if body := request(path, token, 200).Body.String(); !strings.Contains(body, `href="`+target+`" download>`) {
			t.Fatalf("expected download link to %s on %s", target, path)
		}
	}

	draftPath, publishedPath := sourcePath(p.ID, "draft"), sourcePath(p.ID, "published")
	request(draftPath, "", 303)
	request(draftPath, guestCookie, 404)
	request(publishedPath, ownerCookie, 404)
	published := map[string]string{"index.html": "<h1>Public copy</h1>", "css/main.css": "body { color: green; }"}
	first := commit(p.ID, ownerID, published)
	if err := st.SetPersonalPublication(ctx, p.ID, ownerID, "", &first); err != nil {
		t.Fatal(err)
	}
	private := map[string]string{"index.html": "<h1>Private copy</h1>", "scripts/app.js": "// local"}
	edit := commit(p.ID, ownerID, private)
	const imageBytes = "\x89PNG\r\n\x1a\nfixture"
	if err := st.UploadDraftImage(ctx, edit, "image/png", []byte(imageBytes)); err != nil {
		t.Fatal(err)
	}
	edit = getDraft(p.ID, ownerID)
	paths, err := st.RevisionImagePaths(ctx, p.ID, edit.HeadID)
	if err != nil || len(paths) != 1 {
		t.Fatalf("uploaded image missing: %v, %v", paths, err)
	}
	private[paths[0]] = imageBytes
	findLink("/personal?view=draft", ownerCookie, draftPath)
	findLink("/personal", ownerCookie, publishedPath)
	archive(draftPath+"?revision="+first.HeadID, ownerCookie, p.Slug+"-draft.zip", private)
	archive(publishedPath+"?revision="+edit.HeadID, ownerCookie, p.Slug+"-published.zip", published)
	request(publishedPath, guestCookie, 404)
	if err := st.SetPersonalPublication(ctx, p.ID, ownerID, first.HeadID, nil); err != nil {
		t.Fatal(err)
	}
	request(publishedPath, ownerCookie, 404)

	for _, slug := range []string{"hacker-house", "forum"} {
		page, err := st.GetPageBySlug(ctx, slug)
		if err != nil {
			t.Fatal(err)
		}
		live, err := st.Revision(ctx, page.ID, page.LiveID)
		if err != nil {
			t.Fatal(err)
		}
		draftURL, publishedURL := sourcePath(page.ID, "draft"), sourcePath(page.ID, "published")
		secret := map[string]string{"index.html": "<h1>Unsubmitted shared draft</h1>"}
		d := commit(page.ID, ownerID, secret)
		findLink(sharedPath(slug), guestCookie, publishedURL)
		findLink(sharedPath(slug)+"?view=draft", ownerCookie, draftURL)
		archive(draftURL, ownerCookie, slug+"-draft.zip", secret)
		archive(draftURL+"?revision="+d.HeadID, guestCookie, slug+"-draft.zip", live.Files)
		archive(publishedURL+"?revision="+d.HeadID, guestCookie, slug+"-published.zip", live.Files)
	}
}
