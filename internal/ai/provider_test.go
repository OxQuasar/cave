package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	antStart       = `{"type":"message_start","message":{"content":[],"stop_reason":null,"usage":{"input_tokens":12,"cache_creation_input_tokens":3000,"cache_read_input_tokens":0,"output_tokens":1}}}`
	antThinking    = `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`
	antThinkDelta  = `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Plan <the> edit."}}`
	antSignature   = `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-abc"}}`
	antStop0       = `{"type":"content_block_stop","index":0}`
	antToolStart   = `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"cave-write","name":"apply","input":{}}}`
	antToolArg1    = `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"changes\":[{"}}`
	antToolArg2    = `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"op\":\"write\",\"path\":\"index.html\",\"content\":\"new\"}]}"}}`
	antStop1       = `{"type":"content_block_stop","index":1}`
	antToolFinish  = `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":18}}`
	antMessageStop = `{"type":"message_stop"}`
)

func sendFrames(w io.Writer, chunks ...string) {
	for _, chunk := range chunks {
		fmt.Fprintf(w, "data: %s\n\n", chunk)
	}
}

func decodeRequest(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var data map[string]any
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		t.Errorf("decode request: %v", err)
	}
	return data
}

func anthropicFixture(srv *httptest.Server) AnthropicProvider {
	p := Anthropic("test-key")
	p.Client, p.URL, p.Model, p.MaxTokens = srv.Client(), srv.URL, "fixture", 1000
	return p
}

// recordUsage wraps a provider to collect the usage of every call.
func recordUsage(p Provider, usages *[]Usage) Provider {
	return providerFunc(func(ctx context.Context, req Request) (Turn, error) {
		turn, err := p.Turn(ctx, req)
		if turn.Usage != nil {
			*usages = append(*usages, *turn.Usage)
		}
		return turn, err
	})
}

const fixtureProjectContext = `<project_context><file path="guidance.md">Fixture guidance.</file></project_context>`
const fixturePromptCacheKey = "11111111-2222-4333-8444-555555555555"

func runDraft(t *testing.T, p Provider) (string, int, []string, error) {
	t.Helper()
	commits := 0
	files := map[string]string{"index.html": "original"}
	var deltas []string
	text, err := Run(context.Background(), p, userHistory("change index"), files, func(draft map[string]string) error {
		commits++
		if draft["index.html"] != "new" {
			t.Fatalf("bad snapshot: %v", draft)
		}
		return nil
	}, func(s string) error { deltas = append(deltas, s); return nil }, RunOptions{ProjectContext: fixtureProjectContext})
	if files["index.html"] != "original" {
		t.Fatal("run changed the caller's files")
	}
	return text, commits, deltas, err
}

func TestAnthropicFullRun(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := decodeRequest(t, r)
		if r.Header.Get("X-Api-Key") != "test-key" || r.Header.Get("Anthropic-Version") != anthropicVersion || r.Header.Get("Authorization") != "" ||
			r.Header.Get("Accept") != "text/event-stream" || data["model"] != "fixture" || data["max_tokens"] != float64(1000) || data["stream"] != true {
			t.Error("wrong Anthropic headers or common options")
		}
		system := data["system"].([]any)
		if len(system) != 2 {
			t.Errorf("want two system blocks, got %v", system)
			return
		}
		file, editor := system[0].(map[string]any), system[1].(map[string]any)
		if file["text"] != fixtureProjectContext ||
			!strings.Contains(editor["text"].(string), "Cave webpage draft") ||
			data["output_config"].(map[string]any)["effort"] != "medium" || data["thinking"] != nil || len(data["tools"].([]any)) != len(draftTools) {
			t.Error("system prompt, cache marker, effort or tools missing")
		}
		messages := data["messages"].([]any)
		if got, _ := json.Marshal(messages); strings.Contains(string(got), "Fixture guidance.") {
			t.Error("project guidance leaked into messages")
		}
		last := messages[len(messages)-1].(map[string]any)["content"].([]any)
		for _, block := range []map[string]any{file, editor, last[len(last)-1].(map[string]any)} {
			cache, _ := block["cache_control"].(map[string]any)
			if cache["type"] != "ephemeral" || cache["ttl"] != "1h" {
				t.Errorf("expected one-hour Anthropic cache breakpoint, got %v", cache)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if requests.Add(1) == 1 {
			fmt.Fprint(w, ": keepalive\n\nevent: message_start\ndata: ", antStart, "\n\n")
			sendFrames(w, antThinking, antThinkDelta, antSignature, antStop0, antToolStart, antToolArg1, antToolArg2, antStop1,
				`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"files","name":"list","input":{}}}`,
				`{"type":"content_block_stop","index":2}`, antToolFinish, antMessageStop)
			return
		}
		if len(messages) != 3 {
			t.Errorf("wrong replay length: %d", len(messages))
			return
		}
		assistant, results := messages[1].(map[string]any), messages[2].(map[string]any)
		blocks, outputs := assistant["content"].([]any), results["content"].([]any)
		thinking := blocks[0].(map[string]any)
		call := blocks[1].(map[string]any)
		input, _ := json.Marshal(call["input"])
		if assistant["role"] != "assistant" || len(blocks) != 3 || thinking["type"] != "thinking" || thinking["thinking"] != "Plan <the> edit." ||
			thinking["signature"] != "sig-abc" || call["type"] != "tool_use" || call["id"] != "cave-write" || !strings.Contains(string(input), `"content":"new"`) {
			t.Errorf("assistant blocks were not replayed verbatim: %+v", blocks)
		}
		if results["role"] != "user" || len(outputs) != 2 || outputs[0].(map[string]any)["tool_use_id"] != "cave-write" ||
			outputs[1].(map[string]any)["content"] != `{"ok":true,"files":["index.html"]}` {
			t.Errorf("bad tool results: %+v", outputs)
		}
		sendFrames(w,
			`{"type":"message_start","message":{"usage":{"input_tokens":20,"cache_read_input_tokens":3000}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"All "}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done."}}`, antStop0,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`, antMessageStop)
	}))
	defer srv.Close()
	var usages []Usage
	text, commits, deltas, err := runDraft(t, recordUsage(anthropicFixture(srv), &usages))
	if err != nil || text != "All done." || len(deltas) != 2 || commits != 1 || requests.Load() != 2 {
		t.Fatalf("Run = %q, %v; deltas %v, commits %d, requests %d", text, err, deltas, commits, requests.Load())
	}
	want := []Usage{{Model: "fixture", Input: 3012, CacheWrite: 3000, Output: 18}, {Model: "fixture", Input: 3020, CacheRead: 3000, Output: 2}}
	if len(usages) != 2 || usages[0] != want[0] || usages[1] != want[1] {
		t.Fatalf("usage = %+v; want %+v", usages, want)
	}
}

func TestOpenAIFullRun(t *testing.T) {
	for _, codex := range []bool{false, true} {
		t.Run(fmt.Sprintf("codex=%v", codex), func(t *testing.T) {
			p := OpenAI("fixture-key")
			account := ""
			if codex {
				account = "fixture-account"
				p = OpenAICodex("fixture-oauth-token", account)
			}
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := decodeRequest(t, r)
				if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer "+p.Key || body["store"] != false || body["stream"] != true || body["model"] != p.Model {
					t.Error("invalid common Responses request")
				}
				tools, _ := json.Marshal(body["tools"])
				_, limit := body["max_output_tokens"]
				instructions, _ := body["instructions"].(string)
				var sessionID string
				if codex {
					sessionID = fixturePromptCacheKey
				}
				if limit == codex || body["prompt_cache_key"] != fixturePromptCacheKey || r.Header.Get("session-id") != sessionID ||
					r.Header.Get("ChatGPT-Account-ID") != account || !strings.Contains(string(tools), `"strict":false`) {
					t.Error("invalid auth-specific options")
				}
				input := body["input"].([]any)
				first := input[0].(map[string]any)
				if codex {
					if instructions != codexInstructions || first["role"] != "developer" || first["content"] != fixtureProjectContext+"\n\n"+draftPrompt {
						t.Error("Codex instructions must be in the leading developer input")
					}
				} else if instructions != fixtureProjectContext+"\n\n"+draftPrompt || first["role"] != "user" {
					t.Error("OpenAI instructions must be separate from message history")
				}
				inputJSON, _ := json.Marshal(input)
				wantCount := 0
				if codex {
					wantCount = 1
				}
				if strings.Count(string(inputJSON), "Fixture guidance.") != wantCount {
					t.Error("unexpected number of guidance copies in the OpenAI input")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if requests.Add(1) == 1 {
					call := map[string]any{"type": "function_call", "call_id": "call_edit", "name": "apply", "arguments": draftWrite}
					output := []map[string]any{}
					if codex {
						output = append(output, map[string]any{"type": "reasoning", "id": "rs_1", "encrypted_content": "opaque", "summary": []any{}})
					}
					items, _ := json.Marshal(append(output, call))
					sendFrames(w, fmt.Sprintf(`{"type":"response.completed","response":{"status":"completed","output":%s,"usage":{"input_tokens":500,"input_tokens_details":{"cached_tokens":400},"output_tokens":30}}}`, items))
					return
				}
				s := string(inputJSON)
				if !strings.Contains(s, `"type":"function_call_output"`) || !strings.Contains(s, `"call_id":"call_edit"`) || strings.Contains(s, `"role":"developer"`) != codex || strings.Contains(s, `"encrypted_content":"opaque"`) != codex {
					t.Errorf("invalid stateless tool replay: %s", s)
				}
				sendFrames(w, `{"type":"response.output_text.delta","delta":"Done."}`,
					`{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Done."}]}],"usage":{"input_tokens":600,"output_tokens":2}}}`)
			}))
			defer srv.Close()
			p.Client, p.URL = srv.Client(), srv.URL+"/v1/responses"
			var usages []Usage
			commits := 0
			text, err := Run(context.Background(), recordUsage(p, &usages), userHistory("edit this"), map[string]string{"index.html": "old"}, func(files map[string]string) error {
				commits++
				return nil
			}, nil, RunOptions{ProjectContext: fixtureProjectContext, PromptCacheKey: fixturePromptCacheKey})
			want := []Usage{{Model: p.Model, Input: 500, CacheRead: 400, Output: 30}, {Model: p.Model, Input: 600, Output: 2}}
			if err != nil || text != "Done." || commits != 1 || requests.Load() != 2 || len(usages) != 2 || usages[0] != want[0] || usages[1] != want[1] {
				t.Fatalf("run: %q, commits=%d, requests=%d, usage=%+v, err=%v", text, commits, requests.Load(), usages, err)
			}
		})
	}
}

func TestAnthropicInvalidTurnNeverCommits(t *testing.T) {
	prefix := []string{antStart, antThinking, antSignature, antStop0, antToolStart, antToolArg1, antToolArg2, antStop1}
	for _, test := range []struct {
		name   string
		frames []string
	}{
		{"missing-message-stop", append(prefix, antToolFinish)},
		{"missing-block-stop", []string{antStart, antThinking, antStop0, antToolStart, antToolArg1, antToolArg2, antToolFinish, antMessageStop}},
		{"bad-json", []string{antStart, antThinking, antStop0, antToolStart, antToolArg1, antStop1, antToolFinish, antMessageStop}},
		{"null-arg-fragment", append(append([]string{}, prefix[:7]...), `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":null}}`, antStop1, antToolFinish, antMessageStop)},
		{"length", append(prefix, `{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`, antMessageStop)},
		{"unknown-block", append(prefix, `{"type":"content_block_start","index":2,"content_block":{"type":"server_tool_use"}}`, `{"type":"content_block_stop","index":2}`, antToolFinish, antMessageStop)},
		{"text-delta-on-thinking", []string{antStart, antThinking, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"leak"}}`, antStop0}},
		{"empty-redacted", []string{antStart, `{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking"}}`}},
		{"unknown-tool", []string{antStart, strings.Replace(antToolStart, `"index":1`, `"index":0`, 1), `{"type":"content_block_stop","index":0}`, antToolFinish, antMessageStop}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.name == "unknown-tool" {
				test.frames[1] = strings.Replace(test.frames[1], `"apply","input":{}`, `"shell","input":{}`, 1)
			}
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				sendFrames(w, test.frames...)
			}))
			defer srv.Close()
			_, err := Run(context.Background(), anthropicFixture(srv), userHistory("change"), map[string]string{"index.html": ""}, noCommit(t), func(text string) error {
				t.Fatalf("unexpected visible text %q", text)
				return nil
			}, RunOptions{})
			if err == nil || requests.Load() != 1 {
				t.Fatalf("error %v, requests %d", err, requests.Load())
			}
		})
	}
}

func TestProviderKeepsUsageOfFailedTurns(t *testing.T) {
	for _, test := range []struct {
		name   string
		openAI bool
		frames []string
		want   *Usage
	}{
		{"anthropic-cut-after-delta", false, []string{antStart, antThinking, antStop0, antToolStart, antToolArg1, antToolArg2, antStop1, antToolFinish},
			&Usage{Model: "fixture", Input: 3012, CacheWrite: 3000, Output: 18}},
		{"anthropic-no-output-count", false, []string{`{"type":"message_start","message":{"usage":{"input_tokens":5}}}`}, nil},
		{"openai-incomplete", true, []string{`{"type":"response.incomplete","response":{"status":"incomplete","usage":{"input_tokens":9,"output_tokens":4}}}`},
			&Usage{Model: "fixture", Input: 9, Output: 4}},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { sendFrames(w, test.frames...) }))
			defer srv.Close()
			var p Provider = anthropicFixture(srv)
			if test.openAI {
				o := OpenAI("test-key")
				o.Client, o.URL, o.Model = srv.Client(), srv.URL, "fixture"
				p = o
			}
			turn, err := p.Turn(context.Background(), Request{Messages: userHistory("change"), Tools: draftTools})
			if err == nil || len(turn.Calls) != 0 {
				t.Fatalf("failed turn returned output: %+v, %v", turn, err)
			}
			if (turn.Usage == nil) != (test.want == nil) || (turn.Usage != nil && *turn.Usage != *test.want) {
				t.Fatalf("usage = %+v; want %+v", turn.Usage, test.want)
			}
		})
	}
}

func TestProvidersDoNotRedirectOrRetry(t *testing.T) {
	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		for _, openAI := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/openai=%v", code, openAI), func(t *testing.T) {
				var requests atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					requests.Add(1)
					w.Header().Set("Location", "/never")
					w.WriteHeader(code)
				}))
				defer srv.Close()
				var p Provider = anthropicFixture(srv)
				if openAI {
					o := OpenAI("test-key")
					o.Client, o.URL = srv.Client(), srv.URL
					p = o
				}
				_, err := p.Turn(context.Background(), Request{Messages: userHistory("change")})
				var status *HTTPStatusError
				if !errors.As(err, &status) || status.Code != code || requests.Load() != 1 {
					t.Fatalf("error %v, requests %d", err, requests.Load())
				}
			})
		}
	}
}

func TestProviderCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sendFrames(w, antStart, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"start"}}`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	_, err := anthropicFixture(srv).Turn(ctx, Request{Messages: userHistory("change"), OnText: func(string) error { cancel(); return nil }})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want canceled", err)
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

// DeepSeek's Anthropic-format endpoint, as nous configures it by base URL.
func TestAnthropicCompatibleDeepSeek(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := decodeRequest(t, r)
		if r.URL.Path != "/anthropic/v1/messages" || r.Header.Get("X-Api-Key") != "ds-key" || data["model"] != "deepseek-v4-pro" ||
			data["thinking"].(map[string]any)["type"] != "disabled" || data["output_config"] != nil {
			t.Errorf("unexpected DeepSeek request: %s %v", r.URL.Path, data)
		}
		if requests.Add(1) == 2 {
			// DeepSeek's start timeout: an unnamed frame with only an error.
			sendFrames(w, `{"error":{"message":"timed out waiting for generation"}}`)
			return
		}
		system, _ := data["system"].([]any)
		if len(system) != 2 || system[0].(map[string]any)["text"] != fixtureProjectContext {
			t.Errorf("missing DeepSeek project context: %v", system)
			return
		}
		message := data["messages"].([]any)[0].(map[string]any)["content"].([]any)[0]
		for _, block := range append(system, message) {
			cache, _ := block.(map[string]any)["cache_control"].(map[string]any)
			if cache["type"] != "ephemeral" || len(cache) != 1 {
				t.Errorf("compatible endpoint must still omit TTL: %v", cache)
			}
		}
		sendFrames(w, `{"type":"message_start","message":{"usage":{"input_tokens":40,"cache_read_input_tokens":2000,"cache_creation_input_tokens":0}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Hi"}}`, antStop0,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":40,"cache_read_input_tokens":2000,"output_tokens":3}}`, antMessageStop)
	}))
	defer srv.Close()
	p := AnthropicCompatible(srv.URL+"/anthropic/", "ds-key", "deepseek-v4-pro", "disabled")
	p.Client = srv.Client()
	turn, err := p.Turn(context.Background(), Request{System: "s", ProjectContext: fixtureProjectContext, Messages: userHistory("hello"), Tools: draftTools})
	if err != nil || turn.Text != "Hi" || turn.Usage == nil || *turn.Usage != (Usage{Model: "deepseek-v4-pro", Input: 2040, CacheRead: 2000, Output: 3}) {
		t.Fatalf("turn = %+v, %v", turn, err)
	}
	if _, err := p.Turn(context.Background(), Request{Messages: userHistory("again")}); err == nil {
		t.Fatal("an unnamed error frame was not treated as a failed turn")
	}
}

func TestModelSelectionSetsModelAndEffort(t *testing.T) {
	if p := OpenAI("k"); p.Model != "gpt-5.4-mini" || p.params(Request{})["reasoning"].(map[string]string)["effort"] != "none" {
		t.Fatalf("OpenAI default changed: %s", p.Model)
	}
	sol, ok := FindModel(OpenAIModels, "gpt-6.2-sol")
	if p := OpenAI("k").With(sol); !ok || p.Model != "gpt-6.2-sol" || p.params(Request{})["reasoning"].(map[string]string)["effort"] != "low" {
		t.Fatal("Sol must not be sent effort none")
	}
	if p := OpenAICodex("t", "").With(CodexModels[1]); p.Model != "gpt-6-luna" || p.URL != codexResponsesURL {
		t.Fatal("Codex model switch lost the Codex endpoint")
	}
	if m, ok := FindModel(AnthropicModels, "unknown"); ok || m != AnthropicModels[0] {
		t.Fatal("an unknown model must fall back to the default")
	}
	if p := Anthropic("k").With(AnthropicModels[2]); p.Model != "claude-opus-5-5" || p.params(Request{Messages: userHistory("x")})["output_config"].(map[string]string)["effort"] != "medium" {
		t.Fatal("Anthropic model switch")
	}
}
