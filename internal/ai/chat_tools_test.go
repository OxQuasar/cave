package ai

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestReadOnlyChatToolsAndActivity(t *testing.T) {
	const source = "https://example.test/docs"
	files := map[string]string{
		"index.html":    `<link rel="stylesheet" href="css/main.css"><a href="mailto:test@example.test">Mail</a><script src="missing.js"></script>`,
		"css/main.css":  `@import url(theme.css); body { background-image: url(../images/upload.png); }`,
		"css/theme.css": "body {\n  color: green;\n}",
	}
	rounds, searches := 0, 0
	var activity []Activity
	model := providerFunc(func(_ context.Context, r Request) (Turn, error) {
		rounds++
		if !slices.ContainsFunc(r.Tools, func(tool ToolDef) bool { return tool.Name == "web_search" }) {
			t.Fatal("user opted in but tool is missing")
		}
		if rounds == 1 {
			return Turn{Calls: []ToolCall{
				mkCall("a", "search_draft", `{"query":"color:","path_prefix":"css/"}`),
				mkCall("b", "check_preview", `{}`),
				mkCall("c", "web_search", `{}`),
				mkCall("d", "web_search", `{}`),
			}}, nil
		}
		for i, want := range []string{
			`"path":"css/theme.css","line":2`,
			`"issues":[{"path":"index.html","reference":"missing.js"`,
			`"url":"` + source + `"`,
			`"ok":false`,
		} {
			if got := r.Messages[i+2].Content; !strings.Contains(got, want) {
				t.Fatalf("tool %d: %s, want %s", i, got, want)
			}
		}
		return Turn{Text: "Checked."}, nil
	})
	_, err := Run(context.Background(), model, userHistory("check the draft"), files, noCommit(t), nil, RunOptions{
		Images: []string{"images/upload.png"},
		WebSearch: func(context.Context) ([]WebResult, error) {
			searches++
			return []WebResult{{Title: "Docs", URL: source, Description: "Not streamed in activity"}}, nil
		},
		Activity: func(event Activity) error { activity = append(activity, event); return nil },
	})
	if err != nil || searches != 1 || rounds != 2 || len(activity) != 8 {
		t.Fatalf("err=%v searches=%d rounds=%d activity=%+v", err, searches, rounds, activity)
	}
	if activity[0].State != "start" || activity[3].Count != 1 || activity[3].State != "done" || activity[7].State != "failed" ||
		len(activity[5].Sources) != 1 || activity[5].Sources[0].Description != "" {
		t.Fatalf("unexpected completed activity: %+v", activity)
	}
	model = providerFunc(func(_ context.Context, r Request) (Turn, error) {
		if slices.ContainsFunc(r.Tools, func(tool ToolDef) bool { return tool.Name == "web_search" }) {
			t.Fatal("public search advertised without opt-in")
		}
		return Turn{Calls: []ToolCall{mkCall("a", "web_search", `{}`)}}, nil
	})
	if _, err := Run(context.Background(), model, userHistory("private notes"), files, noCommit(t), nil, RunOptions{}); err == nil {
		t.Fatal("search call without opt-in should fail")
	}
}

func TestPreviewCheckBoundsDenseCSS(t *testing.T) {
	files := map[string]string{
		"index.html": "",
		"dense.css":  strings.Repeat(`a{background:url(https://example.test/a.png)}`, 6000),
	}
	if got := checkPreview(files, nil); !got.OK || !got.Truncated || len(*got.Issues) != 0 {
		t.Fatalf("dense CSS was not bounded: %+v", got)
	}
}

func TestBraveSearchUsesOnlyPublicKeywords(t *testing.T) {
	const key = "fixture-key"
	const query = "Cave communities 中文"
	requests := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.Method != "GET" || r.URL.Scheme+"://"+r.URL.Host+r.URL.Path != braveURL || len(r.URL.Query()) != 3 ||
			r.URL.Query().Get("q") != query || r.Body != nil || r.Header.Get("X-Subscription-Token") != key ||
			r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Fatal("unexpected outbound search request")
		}
		const body = `{"web":{"results":[{"title":"Unsafe","url":"http://example.test/"},{"title":"Docs &amp; help","url":"https://example.test/","description":"Reference"}]}}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	results, err := searchWeb(context.Background(), client, key, query)
	if err != nil || len(results) != 1 || results[0].Title != "Docs & help" {
		t.Fatalf("results=%+v err=%v", results, err)
	}
	if _, err := searchWeb(context.Background(), client, key, "https://example.test/"); err == nil || requests != 1 {
		t.Fatal("invalid query should not reach provider")
	}
}
