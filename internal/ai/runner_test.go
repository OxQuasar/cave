package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/OxQuasar/cave/internal/draft"
)

type providerFunc func(context.Context, Request) (Turn, error)

func (p providerFunc) Turn(ctx context.Context, req Request) (Turn, error) { return p(ctx, req) }

func mkCall(id, name, input string) ToolCall {
	return ToolCall{ID: id, Name: name, Input: json.RawMessage(input)}
}

func userHistory(text string) []Message { return []Message{{Role: "user", Content: text}} }

const draftWrite = `{"changes":[{"op":"write","path":"index.html","content":"new"}]}`

func TestFakeDraftEdit(t *testing.T) {
	for _, index := range []string{"", "<body><h1>Hello</h1></BODY>", "<body>" + strings.Repeat("é", maxRead) + "</body>", "<!doctype html><body>" + strings.Repeat("é", 1<<19) + "</body>"} {
		files := map[string]string{"assets/a.css": "body{}", "index.html": index}
		before := cloneDraft(files)
		const prompt = `hello <script>alert('demo')</script>`
		var out []string
		var saved map[string]string
		text, err := Run(context.Background(), Fake{}, userHistory(prompt), files, func(s map[string]string) error {
			if saved != nil || len(out) != 0 {
				t.Fatal("expected one commit before fake's completion text")
			}
			saved = s
			return nil
		}, func(s string) error { out = append(out, s); return nil }, RunOptions{})
		if err != nil || len(out) != 2 || text != strings.Join(out, "") || !strings.Contains(text, "Updated index.html") {
			t.Fatalf("Run = %q, %v; stream %v", text, err, out)
		}
		page := saved["index.html"]
		if !strings.Contains(page, "<h2>Draft update</h2>") || !strings.Contains(page, "&lt;script&gt;") || strings.Contains(page, "<script>") ||
			!strings.Contains(page, "</") || saved["assets/a.css"] != "body{}" || !maps.Equal(files, before) {
			t.Fatal("fake edit did not preserve the draft or escape prompt")
		}
		if index != "" {
			start := strings.Index(page, "\n<section data-cave-demo>")
			end := strings.Index(page, "</section>\n") + len("</section>\n")
			if start < 0 || end <= start || page[:start]+page[end:] != index {
				t.Fatal("fake did not preserve original index bytes")
			}
		}
	}
}

func TestRunAtomicTurnAndReplay(t *testing.T) {
	files := map[string]string{"index.html": "before\nafter", "old.css": "x"}
	history := userHistory("make it new")
	calls := []ToolCall{
		mkCall("change", "apply", `{"changes":[{"op":"edit","path":"index.html","old_string":"before\n","new_string":"new\n"},{"op":"remove","path":"old.css"},{"op":"write","path":"a/a.js","content":""}]}`),
		mkCall("list", "list", `{}`),
		mkCall("peek", "read", `{"path":"index.html","offset":4,"limit":5}`),
	}
	rounds, commits := 0, 0
	p := providerFunc(func(ctx context.Context, req Request) (Turn, error) {
		rounds++
		history, out := req.Messages, req.OnText
		if req.System != draftPrompt || len(req.Tools) != len(draftTools) {
			t.Fatal("request lacks the draft system prompt or tools")
		}
		if rounds == 1 {
			return Turn{Text: "Working. ", Calls: calls}, out("Working. ")
		}
		if rounds != 2 || commits != 1 || len(history) != 5 || history[1].Role != "assistant" || history[1].Content != "Working. " {
			t.Fatalf("unexpected replay: %+v (commits: %d)", history, commits)
		}
		want := []string{`{"ok":true}`, `{"ok":true,"files":["a/a.js","index.html"]}`, `{"ok":true,"content":"after"}`}
		for i, result := range history[2:] {
			if result.Role != "tool" || result.ToolCallID != calls[i].ID || result.Content != want[i] {
				t.Fatalf("unexpected result: %+v", result)
			}
		}
		return Turn{Text: "Done."}, out("Done.")
	})
	var out strings.Builder
	text, err := Run(context.Background(), p, history, files, func(snapshot map[string]string) error {
		commits++
		if !maps.Equal(snapshot, map[string]string{"a/a.js": "", "index.html": "new\nafter"}) || snapshot["index.html"] == files["index.html"] {
			t.Fatalf("incorrect commit: %+v", snapshot)
		}
		return nil
	}, func(s string) error { out.WriteString(s); return nil }, RunOptions{})
	if err != nil || text != "Working. Done." || out.String() != text || files["index.html"] != "before\nafter" || commits != 1 {
		t.Fatalf("Run = %q, %v; files %+v; commits %d", text, err, files, commits)
	}
}

func TestRunRejectsMalformedWholeTurn(t *testing.T) {
	for _, bad := range []ToolCall{
		mkCall("b", "apply", `{"changes":[`),
		mkCall("b", "shell", `{}`),
		mkCall("a", "list", `{}`),
		mkCall("b", "list", `null`),
		mkCall("b", "read", `{"path":"../outside"}`),
		mkCall("b", "apply", `{"changes":[{"op":"write","path":"assets/%2e%2e/file","content":"x"}]}`),
		mkCall("b", "apply", `{"changes":[{"op":"write","path":"x.js","content":"x","content":"y"}]}`),
		mkCall("b", "apply", `{"changes":[{"op":"write","path":"x.js","content":null}]}`),
		mkCall("b", "apply", `{"changes":[{"op":"write","path":"x.js"}]}`),
		mkCall("b", "apply", `{"changes":[{"op":"write","path":"x.js","content":"\ud800"}]}`),
		mkCall("b", "apply", `{"changes":[{"op":"remove","path":"index.html"}]}`),
	} {
		t.Run(bad.Name+"/"+string(bad.Input), func(t *testing.T) {
			p := providerFunc(func(context.Context, Request) (Turn, error) {
				return Turn{Calls: []ToolCall{mkCall("a", "apply", draftWrite), bad}}, nil
			})
			files := map[string]string{"index.html": "original"}
			_, err := Run(context.Background(), p, userHistory("change"), files, noCommit(t), nil, RunOptions{})
			if err == nil || files["index.html"] != "original" {
				t.Fatalf("expected untouched draft and error, got %+v, %v", files, err)
			}
		})
	}
}

func TestRunRollsBackFailedExactMatch(t *testing.T) {
	for _, old := range []string{"aaaa", "missing", "aXaX"} {
		calls := []ToolCall{
			mkCall("first", "apply", draftWrite),
			mkCall("second", "apply", `{"changes":[{"op":"write","path":"x.js","content":"x"},{"op":"edit","path":"test.html","old_string":"aa","new_string":"x"}]}`),
			mkCall("third", "read", `{"path":"index.html"}`),
		}
		rounds := 0
		p := providerFunc(func(_ context.Context, req Request) (Turn, error) {
			rounds++
			if rounds == 1 {
				return Turn{Calls: calls}, nil
			}
			for i, m := range req.Messages[2:] {
				if m.ToolCallID != calls[i].ID || !strings.Contains(m.Content, `"ok":false`) {
					t.Fatalf("bad rollback receipt: %+v", m)
				}
			}
			return Turn{Text: "No change"}, nil
		})
		text, err := Run(context.Background(), p, userHistory("change"), map[string]string{"index.html": "original", "test.html": old}, noCommit(t), nil, RunOptions{})
		if err != nil || text != "No change" || rounds != 2 {
			t.Fatalf("Run = %q, %v; %d rounds", text, err, rounds)
		}
	}
}

func TestRunCancellationAndNoRetry(t *testing.T) {
	failed := errors.New("closed client or lost revision")
	for _, stage := range []string{"context", "onText", "commit", "provider"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var calls int
			p := providerFunc(func(got context.Context, req Request) (Turn, error) {
				calls++
				out := req.OnText
				if got != ctx {
					t.Fatal("provider received the wrong context")
				}
				if stage == "context" {
					cancel()
				}
				if stage == "onText" {
					_ = out("client")
				} // Even a provider that ignores this result cannot commit.
				turn := Turn{Calls: []ToolCall{mkCall("write", "apply", draftWrite)}}
				if stage == "provider" {
					return turn, failed
				}
				return turn, nil
			})
			commit := noCommit(t)
			if stage == "commit" {
				commit = func(map[string]string) error { return failed }
			}
			text, err := Run(ctx, p, userHistory("change"), map[string]string{"index.html": ""}, commit, func(string) error { return failed }, RunOptions{})
			want := failed
			if stage == "context" {
				want = context.Canceled
			}
			if text != "" || !errors.Is(err, want) || calls != 1 {
				t.Fatalf("Run = %q, %v after %d attempts", text, err, calls)
			}
		})
	}
}

func TestRunBoundsAndCommitIsolation(t *testing.T) {
	rounds, commits := 0, 0
	p := providerFunc(func(context.Context, Request) (Turn, error) {
		rounds++
		return Turn{Calls: []ToolCall{mkCall("a", "apply", fmt.Sprintf(`{"changes":[{"op":"write","path":"index.html","content":"%d"}]}`, rounds))}}, nil
	})
	_, err := Run(context.Background(), p, userHistory("change"), map[string]string{"index.html": ""}, func(snapshot map[string]string) error {
		commits++
		if len(snapshot) != 1 {
			t.Fatal("commit callback shares its map with the runner")
		}
		snapshot["extra"] = "not in draft"
		return nil
	}, nil, RunOptions{})
	if err == nil || rounds != maxRounds || commits != maxRounds-1 {
		t.Fatalf("rounds %d, commits %d, err %v", rounds, commits, err)
	}
	rounds = 0
	_, err = Run(context.Background(), p, userHistory(strings.Repeat("x", MaxContextBytes)), nil, noCommit(t), nil, RunOptions{})
	if err == nil || rounds != 0 {
		t.Fatalf("oversized history dispatched %d calls, err %v", rounds, err)
	}
	_, err = Run(context.Background(), p, userHistory("change"), map[string]string{"index.html": strings.Repeat("x", draft.MaxBytes)}, noCommit(t), nil, RunOptions{})
	if err == nil || rounds != 0 {
		t.Fatalf("oversized draft dispatched %d calls, err %v", rounds, err)
	}
}

func TestRunEditsDraftAtSharedLimit(t *testing.T) {
	const path = "bundle.js"
	const marker = "// start\n"
	const replacement = "// ready\n"
	const index = `<script src="bundle.js"></script>`
	body := marker + strings.Repeat(" ", draft.MaxBytes-len(marker)-len(path)-len("index.html")-len(index))
	files := map[string]string{"index.html": index, path: body}
	rounds, commits := 0, 0
	provider := providerFunc(func(_ context.Context, req Request) (Turn, error) {
		rounds++
		if rounds == 1 {
			return Turn{Calls: []ToolCall{mkCall("change", "apply", `{"changes":[{"op":"edit","path":"bundle.js","old_string":"// start\n","new_string":"// ready\n"}]}`)}}, nil
		}
		return Turn{Text: "Done"}, nil
	})
	_, err := Run(context.Background(), provider, userHistory("edit the bundle header"), files, func(next map[string]string) error {
		commits++
		if next[path] != replacement+body[len(marker):] || next["index.html"] != index {
			t.Fatal("large draft edit did not preserve untouched source")
		}
		return nil
	}, nil, RunOptions{})
	if err != nil || commits != 1 || rounds != 2 {
		t.Fatalf("large draft: %v, commits=%d rounds=%d", err, commits, rounds)
	}
}

func noCommit(t *testing.T) func(map[string]string) error {
	t.Helper()
	return func(map[string]string) error { t.Fatal("draft commit must not be called"); return nil }
}
