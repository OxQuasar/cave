package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/draft"
	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
)

func TestCommunitySubpagesPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	if err := st.Seed(ctx, ""); err != nil {
		t.Fatal(err)
	}
	login := func(alias string, approve bool) (string, string) {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		u, err := openFixtureSession(ctx, st, alias+"@subpage.test", hash, time.Now().UTC().Add(time.Hour))
		if err == nil && approve {
			err = submitFixtureEntry(ctx, st, u.ID, alias, "Subpages fixture", "en", store.EntryOptions{})
		}
		if err != nil {
			t.Fatal(err)
		}
		return cookie, u.ID
	}
	admin, adminID := login("root-admin", true)
	member, memberID := login("approved-non-roster", true)
	pending, _ := login("unapproved", false)

	files := map[string]string{
		"index.html":         `<a href="./books/reader.html">Original reader</a>`,
		"books/reader.html":  `<a href="./summary.html">Original summary</a>`,
		"books/summary.html": `<a href="./reader.html">Original reader</a>`,
	}
	spare := draft.MaxBytes - 40 - len("filler.txt")
	for name, body := range files {
		spare -= len(name) + len(body)
	}
	files["filler.txt"] = strings.Repeat("a", spare)
	root, err := st.CreateCommunity(ctx, adminID, "Test Library", "Library fixtures", files)
	if err != nil {
		t.Fatal(err)
	}
	rootPath := pagePath(root)
	const appOrigin, previewOrigin = "https://cave.example", "https://preview.example"
	pv, err := preview.New(st, appOrigin, previewOrigin, bytes.Repeat([]byte{0x27}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, Config{AppURL: appOrigin, PreviewURL: previewOrigin, PreviewLink: pv.Link})
	call := func(method, path, cookie, bearer string, payload any, status int) *httptest.ResponseRecorder {
		t.Helper()
		body, media := "", ""
		switch v := payload.(type) {
		case nil:
		case url.Values:
			body, media = v.Encode(), "application/x-www-form-urlencoded"
		default:
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			body, media = string(data), "application/json"
		}
		r := httptest.NewRequest(method, appOrigin+path, strings.NewReader(body))
		r.Header.Set("Origin", appOrigin)
		r.Header.Set("Content-Type", media)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s = %d, want %d: %.512s", method, path, w.Code, status, w.Body.String())
		}
		return w
	}
	read := func(w *httptest.ResponseRecorder) map[string]string {
		t.Helper()
		var values map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &values); err != nil {
			t.Fatal(err)
		}
		return values
	}
	public := func(p store.Page, file string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/live/"+p.Slug+"/"+file, nil)
		r.Host = "preview.example"
		pv.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("preview %s/%s = %d, want %d", p.Slug, file, w.Code, status)
		}
		return w.Body.String()
	}
	originalReader := public(root, "books/reader.html", 200)
	originalSummary := public(root, "books/summary.html", 200)
	create := func(parent store.Page, name string) store.Page {
		t.Helper()
		w := call("POST", pagePath(parent)+"/subpages", admin, "", url.Values{"name": {name}}, 303)
		path := w.Header().Get("Location")
		key, ok := strings.CutPrefix(path, rootPath+"/p/")
		if !ok || key == "" || strings.Contains(key, "/") {
			t.Fatalf("child URL does not use a stable key: %q", path)
		}
		key, err := url.PathUnescape(key)
		if err != nil {
			t.Fatal(err)
		}
		page, err := st.CommunitySubpage(ctx, root.Slug, key)
		if err != nil || page.ParentID != parent.ID || page.RootID() != root.ID || pagePath(page) != path {
			t.Fatalf("child did not resolve to the right ancestors: %+v, %v", page, err)
		}
		return page
	}
	name := url.Values{"name": {"Shelf"}}
	call("POST", rootPath+"/subpages", "", "", name, 401)
	call("POST", rootPath+"/subpages", pending, "", name, 403)
	call("POST", rootPath+"/subpages", member, "", name, 403)
	call("POST", "/shared/forum/subpages", admin, "", name, 404)
	shelf := create(root, "Shelf")
	call("POST", rootPath+"/subpages", admin, "", url.Values{"name": {"shelf"}}, 409)
	volume := create(shelf, "Volume II")
	deep := create(volume, "深層頁面")
	if pagePath(volume) != rootPath+"/p/volume-ii" || pagePath(deep) != rootPath+"/p/"+url.PathEscape("深層頁面") {
		t.Fatal("omitting the URL name should use a readable slug derived from the title")
	}
	call("POST", rootPath+"/subpages", admin, "", url.Values{"name": {"Invalid URL Name"}, "url_slug": {"UPPER"}}, 400)
	sibling := create(shelf, "Sibling")
	call("POST", pagePath(deep)+"/subpages", member, "", name, 403)
	call("GET", sharedPath(deep.Slug), "", "", nil, 404)
	call("GET", "/shared/hacker-house/p/"+deep.Slug, "", "", nil, 404)
	if directory := call("GET", "/directory", "", "", nil, 200).Body.String(); !strings.Contains(directory, rootPath) || strings.Contains(directory, pagePath(shelf)) {
		t.Fatal("directory should list the community, not its subpages")
	}
	pageLink := func(path string) string { return `data-cave-page-link href="` + path + `"` }
	rootHTML := call("GET", rootPath, "", "", nil, 200).Body.String()
	canvas := strings.Index(rootHTML, `class="community-canvas"`)
	index := strings.Index(rootHTML, `class="subpage-nav subpage-index"`)
	if canvas < 0 || index <= canvas || !strings.Contains(rootHTML[index:], "<summary>Index</summary>") ||
		!strings.Contains(rootHTML[index:], pageLink(pagePath(shelf))) || strings.Contains(rootHTML, `href="`+pagePath(volume)+`"`) {
		t.Fatal("public root did not expose only its immediate child in the bottom Index")
	}
	html := call("GET", pagePath(deep)+"?lang=zh-CN", "", "", nil, 200).Body.String()
	_, after, _ := strings.Cut(html, `data-cave-public-links>`)
	registry, _, _ := strings.Cut(after, `</script>`)
	var links publicCommunityLinks
	if err := json.Unmarshal([]byte(registry), &links); err != nil {
		t.Fatalf("invalid public registry on leaf: %v", err)
	}
	if links.Paths[pagePath(sibling)] != pagePath(sibling) || links.Previews[sibling.Slug] != sibling.PublicRevisionID() {
		t.Fatal("a published work on another branch should be linkable from the leaf")
	}
	if strings.Contains(html, `class="subpage-nav subpage-index"`) {
		t.Fatal("leaf page unexpectedly had an Index")
	}
	trail := []string{`aria-label="页面位置"`, pageLink(rootPath), pageLink(pagePath(shelf)), pageLink(pagePath(volume)), `aria-current="page">` + deep.Title}
	for _, part := range trail {
		_, rest, ok := strings.Cut(html, part)
		if !ok {
			t.Fatalf("missing or misordered path component %q", part)
		}
		html = rest
	}
	if shell := call("GET", pagePath(deep), "", "", nil, 200).Body.String(); !strings.Contains(shell, `href="`+rootPath+`/members"`) || !strings.Contains(shell, `data-community-join="`+rootPath+`/join"`) {
		t.Fatal("subpage membership did not point to the same community")
	}
	const roster = ".cave/data/members"
	if got, want := public(deep, roster, 200), public(root, roster, 200); got != want || !strings.Contains(want, `"alias":"root-admin"`) {
		t.Fatal("subpage public data did not use the community's existing roster")
	}
	memberDraft := call("GET", draftPath(volume, ""), member, "", nil, 200).Body.String()
	if !strings.Contains(memberDraft, `data-storage-drafter="`+memberID+`"`) || strings.Contains(memberDraft, pagePath(volume)+"/subpages") {
		t.Fatal("ordinary approved account should have private edits but not subpage creation")
	}
	if shell := call("GET", draftPath(volume, "")+"&panel=settings", admin, "", nil, 200).Body.String(); !strings.Contains(shell, `data-agent-path="`+pagePath(volume)+`/agent"`) {
		t.Fatal("child settings do not target the exact child page")
	}

	pair := func(p store.Page) string {
		t.Helper()
		form := url.Values{"allow_submit_and_publish": {"yes"}}
		code := read(call("POST", pagePath(p)+"/agent/pair", admin, "", form, 200))["code"]
		return read(call("POST", "/api/agent/exchange", "", "", map[string]string{"code": code}, 200))["token"]
	}
	rootToken, siblingToken, childToken := pair(root), pair(sibling), pair(volume)
	var desc map[string]any
	if err := json.Unmarshal(call("GET", "/api/agent/status", "", childToken, nil, 200).Body.Bytes(), &desc); err != nil {
		t.Fatal(err)
	}
	if desc["page_path"] != pagePath(volume) || desc["page_id"] != volume.ID || desc["draft_owner_id"] != adminID || desc["can_submit_proposals"] != true {
		t.Fatal("child grant did not advertise its exact scope and inherited opt-in")
	}
	const turn = "0e15dd2e-8f68-4fcd-bb6a-d7cc109802df"
	w := call("POST", "/api/agent/messages", "", childToken, map[string]string{"turn_id": turn, "prompt": "Stage Volume II"}, 200)
	var initial store.AgentSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &initial); err != nil || initial.RevisionID != volume.LiveID {
		t.Fatalf("agent did not load the child snapshot: %v", err)
	}
	childFiles := map[string]string{
		"index.html":         `<link rel="stylesheet" href="./cover.css"><a href="./books/reader.html">New reader</a>`,
		"books/reader.html":  `<a href="./summary.html">New summary</a>`,
		"books/summary.html": `<a href="../index.html">Back to Volume II</a>`,
		"cover.css":          `body { color: teal; }`,
	}
	finish := func(token string, snapshot map[string]string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return call("POST", "/api/agent/finish", "", token, map[string]any{"turn_id": turn, "revision_id": initial.RevisionID, "files": snapshot}, status)
	}
	oversize := maps.Clone(childFiles)
	oversize["too-big.txt"] = strings.Repeat("b", draft.MaxBytes)
	finish(childToken, oversize, 400)
	finish(rootToken, childFiles, 409)
	finish(siblingToken, childFiles, 409)
	candidate := read(finish(childToken, childFiles, 200))["revision_id"]
	if !revisionID(candidate) || candidate == initial.RevisionID {
		t.Fatal("did not stage a new exact revision")
	}
	public(volume, "books/reader.html", 404)
	if zip := call("GET", sourcePath(volume.ID, "draft"), member, "", nil, 200); bytes.Contains(zip.Body.Bytes(), []byte("books/reader.html")) {
		t.Fatal("another account downloaded the admin's staged child work")
	}
	if zip := call("GET", sourcePath(volume.ID, "draft"), admin, "", nil, 200); !bytes.Contains(zip.Body.Bytes(), []byte("books/reader.html")) {
		t.Fatal("the draft owner could not download the staged child work")
	}
	proposal := read(call("POST", "/api/agent/submit", "", childToken, map[string]string{"revision_id": candidate}, 200))
	decision := map[string]string{"proposal_id": proposal["proposal_id"], "candidate_id": candidate}
	call("POST", "/api/agent/approve", "", rootToken, decision, 403)
	call("POST", "/api/agent/approve", "", siblingToken, decision, 403)
	if _, err := ctx.Value(fixtureDBKey{}).(*sql.DB).ExecContext(ctx, `DELETE FROM page_admins WHERE page_id=$1 AND user_id=$2`, root.ID, adminID); err != nil {
		t.Fatal(err)
	}
	call("POST", "/api/agent/approve", "", childToken, decision, 403)
	if _, err := ctx.Value(fixtureDBKey{}).(*sql.DB).ExecContext(ctx, `INSERT INTO page_admins (page_id,user_id) VALUES ($1,$2)`, root.ID, adminID); err != nil {
		t.Fatal(err)
	}
	call("POST", "/api/agent/approve", "", childToken, decision, 200)
	if got, err := st.GetPage(ctx, volume.ID); err != nil || got.LiveID != candidate {
		t.Fatalf("published pin did not move to the exact child revision: %v", err)
	}
	for _, p := range []store.Page{root, shelf, deep, sibling} {
		if got, err := st.GetPage(ctx, p.ID); err != nil || got.LiveID != p.LiveID {
			t.Fatalf("publishing the child changed %s: %v", p.Title, err)
		}
	}
	if rev, err := st.Revision(ctx, root.ID, root.LiveID); err != nil || !maps.Equal(rev.Files, files) || public(root, "books/reader.html", 200) != originalReader || public(root, "books/summary.html", 200) != originalSummary {
		t.Fatalf("root source or stable reader routes changed: %v", err)
	}
	for file, fragment := range map[string]string{"": `href="./books/reader.html"`, "books/reader.html": `href="./summary.html"`, "books/summary.html": `href="../index.html"`, "cover.css": "color: teal"} {
		if !strings.Contains(public(volume, file, 200), fragment) {
			t.Fatalf("child preview did not serve %q from its own revision", file)
		}
	}
	if shell := call("GET", pagePath(volume)+"?lang=zh-CN", "", "", nil, 200).Body.String(); !strings.Contains(shell, previewOrigin+"/live/"+volume.Slug+"/"+candidate+"/") || !strings.Contains(shell, `href="`+pagePath(deep)+`"`) {
		t.Fatal("trusted shell did not embed its pinned preview and expose the deeper link")
	}

	if err := st.ProposeDeletion(ctx, root.ID, adminID); err != nil {
		t.Fatal(err)
	}
	if count, err := st.SettleDeletions(ctx, time.Now().UTC().Add(store.DeletionWeek+time.Minute)); err != nil || count != 1 {
		t.Fatalf("community deletion did not settle: %d, %v", count, err)
	}
	call("GET", pagePath(deep), "", "", nil, 404)
	call("GET", reviewPath(volume.ID), "", "", nil, 404)
	call("GET", "/api/agent/status", "", childToken, nil, 401)
	public(volume, "books/reader.html", 404)
}
