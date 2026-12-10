package preview

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestPublishedBookmarkSchemes(t *testing.T) {
	s, f := newFixture(t)
	p := f.pages["personal"]
	p.OwnerID, p.PublishedID = personalID, personalLive
	f.pages["personal"] = p
	f.bookmarks = map[string][]store.Bookmark{personalID: {
		{Title: "App link", URL: "my-app://item", Public: true},
		{Title: "Unsafe", URL: "javascript:alert(1)", Public: true},
	}}
	assertResponse(t, request(s, "GET", "/live/personal/.cave/data/bookmarks"), 200, `{"items":[{"title":"App link","url":"my-app://item"}],"nextCursor":null}`)
}

func TestPublicDataScopeAndPagination(t *testing.T) {
	s, f := newFixture(t)
	f.pages["another"] = store.Page{ID: "8c337d88-d99f-422e-8383-77ff30c11d50", Slug: "another", Kind: "shared", LiveID: liveID}
	f.rosters = map[string][]store.CommunityMember{sharedID: {
		{Profile: store.Profile{ID: sharedID, Alias: "Alice", AboutMe: "Public bio"}, Admin: true},
		{Profile: store.Profile{ID: personalID, Alias: "Bob"}},
	}}
	const endpoint = ".cave/data/members"
	const live = "/live/hacker-house/"
	grant := strings.TrimSuffix(strings.TrimPrefix(s.Link(sharedID, draftID), previewOrigin), "index.html")
	for _, prefix := range []string{live, live + liveID + "/", grant} {
		response := request(s, "GET", prefix+endpoint+"?limit=1")
		const expected = `{"items":[{"alias":"Alice","about":"Public bio","profileURL":"` + appOrigin + `/members/` + sharedID + `"}],"nextCursor":"1"}`
		assertResponse(t, response, 200, expected)
		if response.Header().Get("Access-Control-Allow-Origin") != "*" || response.Header().Get("Content-Type") != contentType(".json") {
			t.Fatalf("unexpected data headers: %v", response.Header())
		}
		assertHardening(t, response)
		assertResponse(t, request(s, "HEAD", prefix+endpoint), 200, "")
		response = request(s, "GET", prefix+".cave/data.js")
		if response.Code != 200 || response.Header().Get("Content-Type") != contentType(".js") || !strings.Contains(response.Body.String(), `credentials: "omit"`) {
			t.Fatalf("expected SDK in %s", prefix)
		}
	}
	w := request(s, "GET", live+endpoint+"?limit=1&cursor=1")
	var second struct {
		Items      []map[string]string `json:"items"`
		NextCursor *string             `json:"nextCursor"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &second); w.Code != 200 || err != nil || len(second.Items) != 1 || second.Items[0]["alias"] != "Bob" || second.NextCursor != nil {
		t.Fatalf("unexpected second page: %d %s (%v)", w.Code, w.Body, err)
	}
	assertResponse(t, request(s, "GET", "/live/another/"+endpoint), 200, `{"items":[],"nextCursor":null}`)
	for _, target := range []string{
		"/" + endpoint, "/p/invalid/" + endpoint, "/live/personal/" + endpoint,
		live + draftID + "/" + endpoint, live + ".cave/data/private", live + endpoint + "/",
	} {
		assertResponse(t, request(s, "GET", target), 404, "Not Found\n")
	}
	for _, query := range []string{"page=another", "limit=51", "limit=1&limit=2", "cursor=10001", "cursor=-1", "limit="} {
		assertResponse(t, request(s, "GET", live+endpoint+"?"+query), 400, "Bad Request\n")
	}
	assertResponse(t, request(s, http.MethodPost, live+endpoint), http.StatusMethodNotAllowed, "Method Not Allowed\n")
	expires := s.now().Add(grantTTL)
	s.now = func() time.Time { return expires }
	assertResponse(t, request(s, "GET", grant+endpoint), 404, "Not Found\n")
	if len(f.reads) != 0 {
		t.Fatal("data requests should not load revision files")
	}
}
