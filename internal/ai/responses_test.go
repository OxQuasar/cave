package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpenAIResponsesDraft(t *testing.T) {
	for _, codex := range []bool{false, true} {
		t.Run(fmt.Sprintf("codex=%v", codex), func(t *testing.T) {
			p := OpenAI("fixture-key")
			account := ""
			if codex {
				account = "fixture-account"
				p = OpenAICodex("fixture-oauth-token", account)
			}
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := decodeRequest(t, r)
				if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer "+p.Key || body["store"] != false || body["stream"] != true || body["model"] != p.Model {
					t.Error("invalid common Responses request")
				}
				tools, _ := json.Marshal(body["tools"])
				_, cap := body["max_output_tokens"]
				_, instructions := body["instructions"]
				if cap == codex || instructions != codex || r.Header.Get("ChatGPT-Account-ID") != account || !strings.Contains(string(tools), `"strict":false`) {
					t.Error("invalid auth-specific options")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) == 1 {
					call := map[string]any{"type": "function_call", "call_id": "call_edit", "name": "apply", "arguments": draftWrite}
					output := []map[string]any{}
					if codex {
						output = append(output, map[string]any{"type": "reasoning", "id": "rs_1", "encrypted_content": "opaque", "summary": []any{}})
					}
					items, _ := json.Marshal(append(output, call))
					sendFrames(w, fmt.Sprintf(`{"type":"response.completed","response":{"status":"completed","output":%s}}`, items))
					return
				}
				input, _ := json.Marshal(body["input"])
				s := string(input)
				if !strings.Contains(s, `"type":"function_call_output"`) || !strings.Contains(s, `"call_id":"call_edit"`) || !strings.Contains(s, `"role":"developer"`) || strings.Contains(s, `"encrypted_content":"opaque"`) != codex {
					t.Errorf("invalid stateless tool replay: %s", s)
				}
				sendFrames(w, `{"type":"response.output_text.delta","delta":"Done."}`,
					`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Done."}]}]}}`)
			}))
			defer srv.Close()
			p.URL = srv.URL + "/v1/responses"
			commits := 0
			var streamed strings.Builder
			text, err := Run(context.Background(), p, userHistory("edit this"), map[string]string{"index.html": "old"}, func(files map[string]string) error {
				commits++
				if files["index.html"] != "new" {
					t.Error("tool did not edit the draft")
				}
				return nil
			}, func(s string) error { streamed.WriteString(s); return nil })
			if err != nil || text != "Done." || streamed.String() != text || commits != 1 || calls.Load() != 2 {
				t.Fatalf("run: %q / %q, commits=%d, turns=%d, err=%v", text, streamed.String(), commits, calls.Load(), err)
			}
		})
	}
}

func TestResponsesIncompleteDoesNotExecuteTool(t *testing.T) {
	for _, tail := range []string{"", `{"type":"response.incomplete","response":{"status":"incomplete"}}`} {
		frames := `data: {"type":"response.output_item.done","item":{"type":"function_call","status":"completed","name":"apply","call_id":"call_x","arguments":"{}"}}` + "\n\n"
		if tail != "" {
			frames += "data: " + tail + "\n\n"
		}
		if turn, err := streamResponses(newSSE(strings.NewReader(frames)), &streamState{ctx: context.Background()}); err == nil || len(turn.Calls) != 0 {
			t.Fatalf("incomplete stream returned a consumable turn: %+v, %v", turn, err)
		}
	}
}
