package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/preview"
	"github.com/OxQuasar/cave/internal/store"
)

func TestPersonalPublicationPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const appOrigin, previewOrigin = "https://cave.example", "https://preview.example"
	pv, err := preview.New(st, appOrigin, previewOrigin, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h := New(st, Config{AppURL: appOrigin, PreviewURL: previewOrigin, PreviewLink: pv.Link})
	member := func(alias string) (string, string) {
		t.Helper()
		now := time.Now().UTC()
		email := alias + "@cave.test"
		token, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		u, err := openFixtureSession(ctx, st, email, hash, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if err := submitFixtureEntry(ctx, st, u.ID, alias, "Public introduction", "en", store.EntryOptions{}); err != nil {
			t.Fatal(err)
		}
		return u.ID, token
	}
	owner, ownerToken := member("Owner")
	_, otherToken := member("Visitor")
	p, err := st.PersonalPage(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	profilePath := "/members/" + owner
	actionPath := "/pages/" + p.ID + "/draft/"
	publicPath := "/live/" + p.Slug + "/"
	if err := st.AddBookmark(ctx, owner, store.Bookmark{Title: "Public bookmark", URL: "https://cave.test/", Public: true}); err != nil {
		t.Fatal(err)
	}

	request := func(token, path string, form url.Values, want int) *httptest.ResponseRecorder {
		t.Helper()
		method := http.MethodGet
		if form != nil {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, appOrigin+path, strings.NewReader(form.Encode()))
		if token != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: token})
		}
		r.Header.Set("Origin", appOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	previewFile := func(path string, status int, wantBody string) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = "preview.example"
		pv.ServeHTTP(w, r)
		if w.Code != status || (status == 200 && w.Body.String() != wantBody) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("preview %s: status %d, body %q, cache %q", path, w.Code, w.Body, w.Header().Get("Cache-Control"))
		}
	}
	profile := func(pin string) {
		t.Helper()
		body := request("", profilePath, nil, 200).Body.String()
		if strings.Contains(body, "@cave.test") || strings.Contains(body, "data-draft-frame") || strings.Contains(body, "Private edit") {
			t.Fatal("public profile lost public fields or exposed private content")
		}
		if pin == "" {
			if strings.Contains(body, "<iframe") || !strings.Contains(body, "Public introduction") || !strings.Contains(body, "Public bookmark") {
				t.Fatal("an unpublished profile should show metadata instead of a canvas")
			}
		} else if !strings.Contains(body, `sandbox="allow-scripts" referrerpolicy="no-referrer" src="`+previewOrigin+pin+`#cave-storage=`) {
			t.Fatal("profile is missing the exact sandboxed publication")
		} else {
			for name, want := range map[string]string{"page": "Public introduction", "bookmarks": "Public bookmark"} {
				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodGet, pin+".cave/data/"+name, nil)
				r.Host = "preview.example"
				pv.ServeHTTP(w, r)
				if w.Code != 200 || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "Private") || strings.Contains(w.Body.String(), "@cave.test") {
					t.Fatalf("unexpected public %s payload: %d %s", name, w.Code, w.Body.String())
				}
			}
		}
	}
	getDraft := func() store.Draft {
		t.Helper()
		d, err := st.GetDraft(ctx, p.ID, owner)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	commit := func(d store.Draft, body, css string) store.Draft {
		t.Helper()
		if _, err := st.CommitAIEdit(ctx, d, map[string]string{"index.html": body, "style.css": css}, true); err != nil {
			t.Fatal(err)
		}
		return getDraft()
	}
	fields := func(d store.Draft, expected string) url.Values {
		return url.Values{"base_id": {d.BaseID}, "head_id": {d.HeadID}, "published_id": {expected}}
	}

	if body := request("", "/users", nil, 200).Body.String(); !strings.Contains(body, `href="`+profilePath+`">Owner</a>`) {
		t.Fatal("Users does not link to the member's homepage")
	}
	profile("")
	if body := request(ownerToken, "/personal", nil, 200).Body.String(); !strings.Contains(body, "Public introduction") || !strings.Contains(body, "Public bookmark") || !strings.Contains(body, `href="/personal?view=draft">Edit draft</a>`) || strings.Contains(body, "<iframe") || strings.Contains(body, "data-chat-panel") {
		t.Fatal("unpublished My Home should show only the public profile and link to the draft")
	}
	d := getDraft()
	if body := request(ownerToken, "/personal?view=draft", nil, 200).Body.String(); !strings.Contains(body, "Publish this version") || !strings.Contains(body, "Save privately") || !strings.Contains(body, "Cancel changes") {
		t.Fatal("owner is missing My Home publishing controls")
	}
	cancel := actionPath + "cancel?from=home"
	request(ownerToken, cancel, fields(d, ""), 409) // No changes and no published version.
	unsaved := commit(d, `<p>Not published yet</p>`, "")
	request(ownerToken, cancel, fields(unsaved, ""), 303)
	if reset := getDraft(); reset.HeadID != d.HeadID || reset.CanUndoAI {
		t.Fatalf("cancel before first publication did not restore the private base: %+v", reset)
	}
	d = getDraft()
	firstHTML := `<p>First version</p>`
	d = commit(d, firstHTML, "body { color: green }")
	const imageBytes = "assigned image data"
	if err := st.UploadDraftImage(ctx, d, "image/png", []byte(imageBytes)); err != nil {
		t.Fatal(err)
	}
	d = getDraft()
	images, err := st.RevisionImagePaths(ctx, p.ID, d.HeadID)
	if err != nil || len(images) != 1 {
		t.Fatalf("missing fixture image: %v, %v", images, err)
	}
	firstPin := publicPath + d.HeadID + "/"
	profile("")
	previewFile(publicPath, 404, "")
	previewFile(firstPin+"style.css", 404, "")
	previewFile(firstPin+images[0], 404, "")
	publish := actionPath + "publish?from=home"
	request(otherToken, publish, fields(d, ""), 404)
	publishAndSave := func(want store.Draft, previous string) store.Draft {
		t.Helper()
		loc := request(ownerToken, publish, fields(want, previous), 303).Header().Get("Location")
		if !strings.Contains(loc, "notice=published") {
			t.Fatalf("missing successful publication redirect: %s", loc)
		}
		if body := request(ownerToken, loc, nil, 200).Body.String(); !strings.Contains(body, "Saved privately and published to your public homepage.") {
			t.Fatal("missing confirmation that publication also saved privately")
		}
		kept := getDraft()
		page, err := st.PersonalPage(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		if kept.HeadID != want.HeadID || kept.BaseID != want.HeadID || kept.CanUndoAI || page.LiveID != want.HeadID || page.PublishedID != want.HeadID {
			t.Fatalf("publication did not save the exact draft in both places: draft %+v, page %+v", kept, page)
		}
		return kept
	}
	d = publishAndSave(d, "")
	profile(firstPin)
	previewFile(firstPin, 200, firstHTML)
	previewFile(firstPin+"style.css", 200, "body { color: green }")
	previewFile(firstPin+images[0], 200, imageBytes)

	second := commit(d, `<p>Private edit</p>`, "body { color: blue }")
	secondPin := publicPath + second.HeadID + "/"
	request(ownerToken, actionPath+"apply?from=home", fields(second, d.HeadID), 303)
	second = getDraft()
	if second.BaseID != second.HeadID {
		t.Fatal("private save did not advance the private base")
	}
	profile(firstPin)
	if body := request(ownerToken, "/personal", nil, 200).Body.String(); !strings.Contains(documentSource(t, body), firstPin) || strings.Contains(body, second.HeadID) {
		t.Fatal("privately saving edits changed the default My Home view")
	}
	if body := request(ownerToken, "/personal?view=draft", nil, 200).Body.String(); !strings.Contains(documentSource(t, body), second.HeadID) || !strings.Contains(body, `href="/personal">View published page</a>`) {
		t.Fatal("the draft view did not preserve privately saved edits and provide a way back")
	}
	previewFile(publicPath, 200, firstHTML)
	previewFile(secondPin, 404, "")
	thirdHTML := `<p>Third version</p>`
	third := commit(second, thirdHTML, "body { color: black }")
	request(ownerToken, actionPath+"publish?from=home", fields(second, d.HeadID), 409)
	request(ownerToken, cancel, fields(second, d.HeadID), 409)
	request(ownerToken, cancel, fields(third, second.HeadID), 409)
	request(otherToken, cancel, fields(third, d.HeadID), 404)
	thread, err := st.DefaultThread(ctx, p.ID, owner)
	if err != nil {
		t.Fatal(err)
	}
	cancelTo := func(from, target store.Draft, notice string) {
		t.Helper()
		form := fields(from, d.HeadID)
		form.Set("thread_id", thread.ID)
		loc := request(ownerToken, cancel, form, 303).Header().Get("Location")
		if !strings.Contains(loc, "notice="+notice) || !strings.Contains(loc, "thread="+thread.ID) {
			t.Fatalf("missing reset notice or active chat: %s", loc)
		}
		body := request(ownerToken, loc, nil, 200).Body.String()
		if !strings.Contains(documentSource(t, body), target.HeadID) {
			t.Fatal("preview did not switch to the restored version")
		}
		if kept := getDraft(); kept.HeadID != target.HeadID || kept.BaseID != second.HeadID || kept.CanUndoAI {
			t.Fatalf("cancel did not preserve the private checkpoint and clear the old undo point: %+v", kept)
		}
		profile(firstPin)
		previewFile(publicPath, 200, firstHTML)
	}
	cancelTo(third, second, "cancelled-to-save")
	request(ownerToken, cancel, fields(third, d.HeadID), 409) // Retrying the old form must not skip a step.
	cancelTo(second, d, "cancelled-to-public")
	request(ownerToken, cancel, fields(getDraft(), d.HeadID), 409) // No cycling back to the private save.
	request(ownerToken, actionPath+"unpublish?from=home", url.Values{"published_id": {d.HeadID}}, 404)
	previewFile(firstPin+images[0], 200, imageBytes)

	fourthHTML := `<p>New edit after cancel</p>`
	fourth := commit(getDraft(), fourthHTML, "body { color: black }")
	fourthPin := publicPath + fourth.HeadID + "/"
	fourth = publishAndSave(fourth, d.HeadID)
	profile(fourthPin)
	previewFile(fourthPin, 200, fourthHTML)
	previewFile(firstPin, 404, "")
	previewFile(firstPin+images[0], 404, "")

	fifth := commit(fourth, `<p>Unsaved after publishing</p>`, "")
	request(ownerToken, cancel, fields(fifth, fourth.HeadID), 303)
	if reset := getDraft(); reset.HeadID != fourth.HeadID || reset.BaseID != fourth.HeadID {
		t.Fatalf("cancel did not return to the newly published checkpoint: %+v", reset)
	}
	request(ownerToken, cancel, fields(fourth, fourth.HeadID), 409) // Both checkpoints now match.
	profile(fourthPin)
}
