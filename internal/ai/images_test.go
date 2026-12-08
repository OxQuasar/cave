package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSearchImagesThenEditDraft(t *testing.T) {
	const photo = "https://thumb.wikimedia.org/wikipedia/commons/dunes.jpg"
	const source = "https://commons.wikimedia.org/wiki/File:Dunes.jpg"
	requests := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.Method != "GET" || r.URL.Scheme+"://"+r.URL.Host+r.URL.Path != commonsAPI ||
			r.URL.Query().Get("gsrsearch") != "filetype:bitmap Milky Way dunes" || r.Header.Get("Authorization") != "" {
			t.Fatal("unexpected outbound search request")
		}
		const fixture = `{"query":{"pages":[
			{"index":1,"title":"File:Untrusted.jpg","imageinfo":[{"thumburl":"https://outside.example/fake.jpg","descriptionurl":"` + source + `","mime":"image/jpeg","extmetadata":{"LicenseShortName":{"value":"CC0"}}}]},
			{"index":2,"title":"File:Dunes.jpg","imageinfo":[{"thumburl":"` + photo + `","descriptionurl":"` + source + `","mime":"image/jpeg","extmetadata":{"LicenseShortName":{"value":"Public domain"}}}]},
			{"index":3,"title":"File:Other.jpg","imageinfo":[{"thumburl":"` + photo + `","descriptionurl":"` + source + `","mime":"image/jpeg","extmetadata":{"LicenseShortName":{"value":"CC BY 4.0"}}}]}
		]}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fixture))}, nil
	})}
	const css = `body { background-image: url("` + photo + `"); }`
	rounds, commits := 0, 0
	model := providerFunc(func(_ context.Context, req Request) (Turn, error) {
		rounds++
		messages := req.Messages
		switch rounds {
		case 1:
			return Turn{Calls: []ToolCall{
				mkCall("invalid", "search_images", `{"query":"https://example.test/image"}`),
				mkCall("search", "search_images", `{"query":"Milky Way dunes"}`),
			}}, nil
		case 2:
			if requests != 1 || commits != 0 || !strings.Contains(messages[len(messages)-2].Content, `"ok":false`) {
				t.Fatal("invalid search reached the network or search changed the draft")
			}
			var result toolResult
			if err := json.Unmarshal([]byte(messages[len(messages)-1].Content), &result); err != nil || !result.OK || result.Images == nil || len(*result.Images) != 1 || (*result.Images)[0].URL != photo || (*result.Images)[0].Source != source {
				t.Fatalf("unexpected search result: %s", messages[len(messages)-1].Content)
			}
			body, _ := json.Marshal(map[string]any{"changes": []map[string]string{{"op": "write", "path": "style.css", "content": css}}})
			return Turn{Calls: []ToolCall{mkCall("apply", "apply", string(body))}}, nil
		default:
			return Turn{Text: "Set the background."}, nil
		}
	})
	_, err := run(context.Background(), model, userHistory("Find a Milky Way photo for the background"), map[string]string{"index.html": "<h1>My page</h1>"}, func(files map[string]string) error {
		commits++
		if files["style.css"] != css {
			t.Fatalf("draft did not use direct image URL: %s", files["style.css"])
		}
		return nil
	}, nil, RunOptions{}, func(ctx context.Context, q string) ([]imageMatch, error) { return searchCommons(ctx, q, client) })
	if err != nil || rounds != 3 || commits != 1 {
		t.Fatalf("search -> edit failed: %d rounds, %d commits, %v", rounds, commits, err)
	}
}
