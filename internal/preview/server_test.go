package preview

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/postboard"
	"github.com/OxQuasar/cave/internal/store"
)

const (
	appOrigin     = "https://app.example"
	previewOrigin = "https://preview.example:8443"
	sharedID      = "8c337d88-d99f-422e-8383-77ff30c11d48"
	personalID    = "8c337d88-d99f-422e-8383-77ff30c11d49"
	liveID        = "fbfa4428-96ef-4a19-9ba7-eaa214adb015"
	draftID       = "fbfa4428-96ef-4a19-9ba7-eaa214adb016"
	personalLive  = "fbfa4428-96ef-4a19-9ba7-eaa214adb017"
)

var _ Source = (*store.Store)(nil)

type revisionRef struct{ page, revision string }

type fakeSource struct {
	pages     map[string]store.Page
	files     map[revisionRef]store.Revision
	gifs      map[revisionRef]map[string][]byte
	rosters   map[string][]store.CommunityMember
	projects  map[string][]store.Project
	profiles  map[string]store.Profile
	bookmarks map[string][]store.Bookmark
	posts     map[string][]store.ForumPost
	boards    map[string]map[string]postboard.Board
	pagePosts map[string]map[string][]store.PagePost
	reads     []revisionRef
	err       error
}

func (f *fakeSource) GetPage(_ context.Context, id string) (store.Page, error) {
	for _, p := range f.pages {
		if p.ID == id {
			return p, nil
		}
	}
	return store.Page{}, store.ErrNotFound
}

func (f *fakeSource) CommunityMembers(_ context.Context, pageID string, limit, offset int) ([]store.CommunityMember, error) {
	members := f.rosters[pageID]
	start := min(offset, len(members))
	return members[start:min(start+limit, len(members))], nil
}

func (f *fakeSource) PublicProjects(_ context.Context, id string, limit, offset int) ([]store.Project, error) {
	rows := f.projects[id]
	return rows[min(offset, len(rows)):min(offset+limit, len(rows))], nil
}

func (f *fakeSource) PublicProfile(_ context.Context, id string) (store.Profile, error) {
	return f.profiles[id], nil
}

func (f *fakeSource) PublicBookmarks(_ context.Context, id string) ([]store.Bookmark, error) {
	return f.bookmarks[id], nil
}

func (f *fakeSource) ForumPosts(_ context.Context, id, _ string, limit, offset int) ([]store.ForumPost, error) {
	rows := f.posts[id]
	return rows[min(offset, len(rows)):min(offset+limit, len(rows))], nil
}

func (f *fakeSource) PostBoard(_ context.Context, p store.Page, key string) (postboard.Board, error) {
	if (key == postboard.Projects && p.HasProjectBoard()) || (key == postboard.Forum && p.Slug == store.ForumSlug) {
		return postboard.Builtin(key), nil
	}
	if b, ok := f.boards[p.ID][key]; ok {
		return b, nil
	}
	return postboard.Board{}, store.ErrNotFound
}

func (f *fakeSource) PublicPagePosts(_ context.Context, id, key string, limit, offset int) ([]store.PagePost, error) {
	rows := f.pagePosts[id][key]
	return rows[min(offset, len(rows)):min(offset+limit, len(rows))], nil
}

func (f *fakeSource) GetPageBySlug(_ context.Context, slug string) (store.Page, error) {
	p, ok := f.pages[slug]
	if !ok {
		return p, store.ErrNotFound
	}
	return p, nil
}

func (f *fakeSource) Revision(_ context.Context, page, revision string) (store.Revision, error) {
	ref := revisionRef{page, revision}
	f.reads = append(f.reads, ref)
	if f.err != nil {
		return store.Revision{}, f.err
	}
	r, ok := f.files[ref]
	if !ok {
		return r, store.ErrNotFound
	}
	return r, nil
}

func (f *fakeSource) RevisionImage(_ context.Context, page, revision, name string) (string, []byte, error) {
	if body, ok := f.gifs[revisionRef{page, revision}][name]; ok {
		return "image/gif", body, nil
	}
	return "", nil, store.ErrNotFound
}

func newFixture(t *testing.T) (*Server, *fakeSource) {
	t.Helper()
	f := &fakeSource{
		pages: map[string]store.Page{
			"hacker-house": {ID: sharedID, Kind: "shared", LiveID: liveID},
			"personal":     {ID: personalID, Kind: "personal", LiveID: personalLive},
		},
		files: map[revisionRef]store.Revision{
			{sharedID, liveID}:         {ID: liveID, PageID: sharedID, Files: map[string]string{"index.html": "live", "lib/main.js": "export const version = 'live'"}},
			{sharedID, draftID}:        {ID: draftID, PageID: sharedID, Files: map[string]string{"index.html": "draft", "lib/details.html": "details", "lib/main.js": "export const version = 'draft'", "styles/site.css": "body { color: teal; }", "lib/note.txt": "note"}},
			{personalID, personalLive}: {ID: personalLive, PageID: personalID, Files: map[string]string{"index.html": "personal", "lib/main.js": "export const version = 'personal'"}},
		},
	}
	s, err := New(f, appOrigin, previewOrigin, bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Unix(1_800_000_000, 0).UTC() }
	return s, f
}

func request(s *Server, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.Host = s.host
	return record(s, req)
}

func record(s *Server, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func assertResponse(t *testing.T, w *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if w.Code != status || w.Body.String() != body {
		t.Fatalf("response %d %q; want %d %q", w.Code, w.Body.String(), status, body)
	}
}

func TestStorageScriptStaysInsideAuthorizedPreview(t *testing.T) {
	s, _ := newFixture(t)
	const helper = ".cave/storage.js"
	for _, target := range []string{"/" + helper, "/p/invalid/" + helper, "/live/personal/" + helper, "/live/hacker-house/" + draftID + "/" + helper} {
		assertResponse(t, request(s, "GET", target), 404, "Not Found\n")
	}
	grant := strings.TrimSuffix(strings.TrimPrefix(s.Link(personalID, personalLive), previewOrigin), "index.html")
	for _, prefix := range []string{grant, "/live/hacker-house/" + liveID + "/"} {
		w := request(s, "GET", prefix+helper)
		if w.Code != 200 || w.Header().Get("Content-Type") != contentType(".js") || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), appOrigin) {
			t.Fatalf("storage helper status=%d headers=%v", w.Code, w.Header())
		}
	}
}

func TestLiveOnlyReadsCurrentSharedRevision(t *testing.T) {
	s, f := newFixture(t)
	assertResponse(t, request(s, "GET", "/live/hacker-house/"), 200, "live")
	assertResponse(t, request(s, "GET", "/live/hacker-house/lib/main.js?revision="+draftID), 200, "export const version = 'live'")
	assertResponse(t, request(s, "GET", "/live/hacker-house/lib/details.html"), 404, "Not Found\n")
	for _, target := range []string{"/live/personal/", "/live/personal/lib/main.js", "/live/unknown/", "/live/" + draftID + "/index.html"} {
		assertResponse(t, request(s, "GET", target), 404, "Not Found\n")
	}
	if len(f.reads) != 3 {
		t.Fatalf("read an unexpected revision: %+v", f.reads)
	}
	for _, ref := range f.reads {
		if ref != (revisionRef{sharedID, liveID}) {
			t.Fatalf("live read wrong revision: %+v", ref)
		}
	}

	p := f.pages["hacker-house"]
	p.LiveID = draftID
	f.pages["hacker-house"] = p
	req := httptest.NewRequest("GET", "/live/hacker-house/lib/main.js", nil)
	req.Host = s.host
	req.Header.Set("If-None-Match", "*")
	w := record(s, req)
	assertResponse(t, w, 200, "export const version = 'draft'")
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("unexpected live asset headers: %v", w.Header())
	}
}

func TestPrivateLinkPinsPageAndRevision(t *testing.T) {
	s, f := newFixture(t)
	link, err := url.Parse(s.Link(sharedID, draftID))
	if err != nil || link.Scheme != "https" || link.Host != s.host || !strings.HasPrefix(link.Path, "/p/") || !strings.HasSuffix(link.Path, "/index.html") {
		t.Fatalf("invalid Link: %v (%v)", link, err)
	}
	assertResponse(t, request(s, "GET", link.Path), 200, "draft")
	asset := link.ResolveReference(&url.URL{Path: "lib/main.js"})
	assertResponse(t, request(s, "GET", asset.Path), 200, "export const version = 'draft'")
	assertResponse(t, request(s, "GET", link.ResolveReference(&url.URL{Path: "/lib/main.js"}).Path), 404, "Not Found\n")
	assertResponse(t, request(s, "GET", link.ResolveReference(&url.URL{Path: "lib/"}).Path), 404, "Not Found\n")
	for _, ref := range f.reads {
		if ref != (revisionRef{sharedID, draftID}) {
			t.Fatalf("private read wrong revision: %+v", ref)
		}
	}
	assertResponse(t, request(s, "GET", strings.TrimPrefix(s.Link(sharedID, liveID), previewOrigin)), 200, "live")
	assertResponse(t, request(s, "GET", strings.TrimPrefix(s.Link(personalID, personalLive), previewOrigin)), 200, "personal")
	assertResponse(t, request(s, "GET", strings.TrimPrefix(s.Link(personalID, draftID), previewOrigin)), 404, "Not Found\n")
}

func TestGrantIntegrityAndExpiry(t *testing.T) {
	s, f := newFixture(t)
	link := strings.TrimPrefix(s.Link(sharedID, draftID), previewOrigin)
	grant, _, _ := strings.Cut(strings.TrimPrefix(link, "/p/"), "/")
	beforeExpiry := s.now().Add(grantTTL - time.Second)
	expiry := beforeExpiry.Add(time.Second)
	s.now = func() time.Time { return beforeExpiry }
	assertResponse(t, request(s, "GET", link), 200, "draft")
	f.reads = nil

	for _, bad := range []string{
		"/p/invalid/index.html",
		strings.Replace(link, sharedID, personalID, 1),
		strings.Replace(link, draftID, liveID, 1),
		"/p/" + grant + "x/index.html",
	} {
		assertResponse(t, request(s, "GET", bad), 404, "Not Found\n")
	}
	for _, badID := range []string{"", "123", strings.ToUpper(sharedID), sharedID + "/"} {
		if s.Link(badID, draftID) != "" || s.Link(sharedID, badID) != "" {
			t.Fatalf("minted a grant for invalid ID %q", badID)
		}
	}

	s.now = func() time.Time { return expiry }
	assertResponse(t, request(s, "GET", link), 404, "Not Found\n")
	assertResponse(t, request(s, "GET", strings.Replace(link, "index.html", "lib/main.js", 1)), 404, "Not Found\n")
	if len(f.reads) != 0 {
		t.Fatalf("unauthorized reads: %+v", f.reads)
	}
}

func TestCanonicalRoutingAndMethods(t *testing.T) {
	s, f := newFixture(t)
	for _, target := range []string{
		"/live/hacker-house", "/live//index.html", "/live/hacker-house//index.html", "/live/hacker-house/./index.html",
		"/live/hacker-house/lib/../index.html", "/live/hacker-house/lib%2fmain.js", "/live/hacker-house/%69ndex.html",
		"/live/hacker-house/picture.svg", "/live/hacker-house/index.HTML", "/index.html",
		previewOrigin + "/live/hacker-house/", "//live/hacker-house/",
	} {
		t.Run(target, func(t *testing.T) {
			w := request(s, "GET", target)
			assertResponse(t, w, 404, "Not Found\n")
			if w.Header().Get("Location") != "" {
				t.Fatalf("unexpected redirect: %v", w.Header())
			}
		})
	}

	for _, req := range []struct{ method, target string }{
		{"POST", "/live/hacker-house/"}, {"OPTIONS", "/live/hacker-house/"}, {"OPTIONS", "*"},
	} {
		w := request(s, req.method, req.target)
		assertResponse(t, w, 405, "Method Not Allowed\n")
		if w.Header().Get("Allow") != "GET, HEAD" {
			t.Fatalf("missing Allow: %v", w.Header())
		}
	}
	for _, host := range []string{"preview.example", "preview.example:443", "app.example"} {
		req := httptest.NewRequest("GET", "/live/hacker-house/", nil)
		req.Host = host
		req.Header.Set("X-Forwarded-Host", s.host)
		assertResponse(t, record(s, req), 421, "Misdirected Request\n")
	}
	if len(f.reads) != 0 {
		t.Fatalf("invalid request reached Revision: %+v", f.reads)
	}
	w := request(s, "HEAD", "/live/hacker-house/")
	assertResponse(t, w, 200, "")
	if w.Header().Get("Content-Length") != "4" || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("wrong HEAD headers: %v", w.Header())
	}
	assertResponse(t, request(s, "HEAD", "/absent"), 404, "")
}

func TestSandboxHeadersMIMEAndCORS(t *testing.T) {
	s, _ := newFixture(t)
	prefix := strings.TrimSuffix(strings.TrimPrefix(s.Link(sharedID, draftID), previewOrigin), "index.html")
	for _, target := range []string{prefix + "index.html", prefix + "lib/details.html", "/live/hacker-house/"} {
		w := request(s, "GET", target)
		if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("unexpected HTML response: %d %v", w.Code, w.Header())
		}
		assetScope := previewOrigin + prefix
		if strings.HasPrefix(target, "/live/") {
			assetScope = previewOrigin + "/live/hacker-house/"
		}
		csp := w.Header().Get("Content-Security-Policy")
		for _, directive := range []string{
			"sandbox allow-scripts", "default-src 'none'", "base-uri 'none'", "form-action 'none'", "object-src 'none'",
			"frame-src 'none'", "worker-src 'none'", "frame-ancestors " + appOrigin, "script-src 'unsafe-inline' " + assetScope,
			"style-src 'unsafe-inline' " + assetScope, "connect-src " + assetScope,
		} {
			if !strings.Contains("; "+csp+";", "; "+directive+";") {
				t.Errorf("missing exact directive %q in %q", directive, csp)
			}
		}
	}
	for file, mime := range map[string]string{
		"lib/main.js": "text/javascript", "styles/site.css": "text/css", "lib/note.txt": "text/plain",
	} {
		req := httptest.NewRequest("GET", prefix+file, nil)
		req.Host = s.host
		req.Header.Set("Origin", "null")
		req.AddCookie(&http.Cookie{Name: "app_session", Value: "unused"})
		w := record(s, req)
		if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("Content-Type") != mime+"; charset=utf-8" {
			t.Fatalf("wrong asset response for %s: %d %v", file, w.Code, w.Header())
		}
		assertHardening(t, w)
	}
	w := request(s, "GET", prefix+"missing.js")
	assertResponse(t, w, 404, "Not Found\n")
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unexpected CORS on failed response: %v", w.Header())
	}
	assertHardening(t, w)
	assertHardening(t, request(s, "GET", prefix+"index.html"))
}

func assertHardening(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	for name, value := range map[string]string{
		"Cache-Control": "no-store", "Referrer-Policy": "no-referrer", "X-Content-Type-Options": "nosniff",
		"Set-Cookie": "", "Access-Control-Allow-Credentials": "", "Access-Control-Allow-Methods": "",
	} {
		if got := w.Header().Get(name); got != value {
			t.Errorf("%s: got %q; want %q", name, got, value)
		}
	}
}

func TestSourceErrorsDoNotLeak(t *testing.T) {
	s, f := newFixture(t)
	f.err = errors.New("database detail")
	assertResponse(t, request(s, "GET", "/live/hacker-house/"), 503, "Service Unavailable\n")
	f.err = store.ErrForbidden
	assertResponse(t, request(s, "GET", "/live/hacker-house/"), 404, "Not Found\n")
}

func TestNewRequiresDistinctRootOriginsAndDedicatedKey(t *testing.T) {
	key := bytes.Repeat([]byte{0x21}, 32)
	for _, raw := range []string{
		"", "preview.example", "ftp://preview.example", "http://", "http://[::1]", "http://127.1", "https://app.example:8080", "http://preview.example",
		"https://preview.example/preview", "https://preview.example/?", "https://preview.example/#", "https://u@preview.example/",
		"https://preview.example:65536", "https://preview.example:",
	} {
		if _, err := New(&fakeSource{}, appOrigin, raw, key); err == nil {
			t.Errorf("accepted invalid preview origin %q", raw)
		}
	}
	if _, err := New(nil, appOrigin, previewOrigin, key); err == nil {
		t.Error("accepted nil source")
	}
	if _, err := New(&fakeSource{}, appOrigin, previewOrigin, key[:31]); err == nil {
		t.Error("accepted short key")
	}
	s, err := New(&fakeSource{}, "http://localhost:8000", "http://127.0.0.1:8100/", key)
	if err != nil {
		t.Fatal(err)
	}
	link := s.Link(sharedID, draftID)
	key[0] ^= 0xff
	_, _, ok := s.verifyGrant(strings.TrimSuffix(strings.TrimPrefix(link, s.origin+"/p/"), "/index.html"))
	if !ok {
		t.Fatal("mutating the caller's key changed the server's key")
	}
}
