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

const msgStart = `{"type":"message_start","message":{"content":[],"stop_reason":null,"usage":{"input_tokens":12,"output_tokens":0}}}`
const msgToolStart = `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"cave-write","name":"apply","input":{}}}`
const msgToolArg1 = `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"changes\":[{"}}`
const msgToolArg2 = `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"op\":\"write\",\"path\":\"index.html\",\"content\":\"new\"}]}"}}`
const msgBlockStop = `{"type":"content_block_stop","index":0}`
const msgToolFinish = `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":13,"output_tokens":18}}`
const msgStop = `{"type":"message_stop"}`
const chatToolArg1 = `{"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"cave-write","type":"function","function":{"name":"apply","arguments":"{\"changes\":[{"}}]}}]}`
const chatToolArg2 = `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"op\":\"write\",\"path\":\"index.html\",\"content\":\"new\"}]}"}}]}}]}`
const chatToolFinish = `{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`
const chatUsageEvent = `{"choices":[],"usage":{"prompt_tokens":13,"completion_tokens":18,"cost":5.123456789123456789e-6}}`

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

func verifyWire(t *testing.T, r *http.Request, data map[string]any, protocol string) {
	t.Helper()
	if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-key" || r.Header.Get("X-Api-Key") != "" ||
		r.Header.Get("Anthropic-Beta") != "" || r.Header.Get("Anthropic-Version") != "" || r.Header.Get("Accept") != "text/event-stream" {
		t.Error("wrong request method or headers")
	}
	tokenField := "max_tokens"
	if protocol == "openai" {
		tokenField = "max_completion_tokens"
	}
	if data["model"] != "fixture" || data[tokenField] != float64(1000) || data["stream"] != true {
		t.Error("wrong common request options")
	}
	wire, _ := json.Marshal(data)
	for _, field := range []string{"cache_control", "stream_options", "usage", "shell", "web_search", "publish"} {
		// Some words occur in the system instructions as explicitly denied
		// capabilities, so match field names or exact string values.
		if strings.Contains(string(wire), `"`+field+`"`) {
			t.Errorf("unexpected option or tool: %s", field)
		}
	}
	tools, ok := data["tools"].([]any)
	if !ok || len(tools) != 3 {
		t.Fatalf("unexpected wire tools: %+v", data["tools"])
	}
	for i, tool := range tools {
		def := tool.(map[string]any)
		if protocol != "messages" {
			if def["type"] != "function" {
				t.Error("missing function tool type")
			}
			def = def["function"].(map[string]any)
		}
		if def["name"] != draftTools[i].Name {
			t.Errorf("wrong tool: %+v", def)
		}
	}
	switch protocol {
	case "messages":
		if data["thinking"].(map[string]any)["type"] != "disabled" || !strings.Contains(data["system"].(string), "Cave webpage draft") {
			t.Error("Messages request lacks system prompt or disabled thinking")
		}
	case "chat":
		if data["enable_thinking"] != false {
			t.Error("SiliconFlow Chat request lacks disabled thinking")
		}
	case "openai":
		for _, field := range []string{"max_tokens", "enable_thinking", "reasoning", "provider", "thinking"} {
			if _, ok := data[field]; ok {
				t.Errorf("unexpected OpenAI option: %s", field)
			}
		}
		first := data["messages"].([]any)[0].(map[string]any)
		if data["store"] != false || data["reasoning_effort"] != "none" || first["role"] != "developer" || first["content"] != draftPrompt {
			t.Error("wrong OpenAI controls or developer message")
		}
	case "openrouter":
		routing := data["provider"].(map[string]any)
		if data["reasoning"].(map[string]any)["enabled"] != false || routing["allow_fallbacks"] != false || routing["require_parameters"] != true ||
			routing["only"].([]any)[0] != "fixture-upstream" {
			t.Error("OpenRouter reasoning or routing settings missing")
		}
	}
}

func TestHTTPProviderFullRun(t *testing.T) {
	for _, protocol := range []string{"messages", "chat", "openrouter", "openai"} {
		t.Run(protocol, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				data := decodeRequest(t, r)
				verifyWire(t, r, data, protocol)
				history := data["messages"].([]any)
				if requests.Add(1) == 1 {
					if protocol == "messages" {
						fmt.Fprint(w, ": keepalive\n\nevent: message_start\ndata: ", msgStart, "\n\n")
						sendFrames(w, msgToolStart, msgToolArg1, msgToolArg2, msgBlockStop,
							`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"files","name":"list","input":{}}}`,
							`{"type":"content_block_stop","index":1}`, msgToolFinish, msgStop)
					} else {
						usage := chatUsageEvent
						if protocol == "openrouter" {
							usage = strings.Replace(usage, `"choices":[]`, `"choices":[{"index":0,"delta":{"content":"","role":"assistant"},"finish_reason":"tool_calls"}]`, 1)
						}
						sendFrames(w, chatToolArg1, chatToolArg2, chatToolFinish, usage, "[DONE]")
					}
					return
				}
				if protocol == "messages" {
					if len(history) != 3 {
						t.Errorf("wrong Messages replay length: %d", len(history))
						return
					}
					assistant := history[1].(map[string]any)
					user := history[2].(map[string]any)
					calls, results := assistant["content"].([]any), user["content"].([]any)
					if assistant["role"] != "assistant" || user["role"] != "user" || len(calls) != 2 || len(results) != 2 {
						t.Errorf("bad Messages replay: %+v", history)
						return
					}
					var call = calls[0].(map[string]any)
					serialized, _ := json.Marshal(call["input"])
					if call["type"] != "tool_use" || call["name"] != "apply" || !strings.Contains(string(serialized), `"content":"new"`) ||
						results[0].(map[string]any)["type"] != "tool_result" || results[0].(map[string]any)["tool_use_id"] != "cave-write" ||
						results[1].(map[string]any)["tool_use_id"] != "files" || results[1].(map[string]any)["content"] != `{"ok":true,"files":["index.html"]}` {
						t.Errorf("bad Messages call and result pair: %+v", history)
					}
					sendFrames(w,
						`{"type":"message_start","message":{"usage":{"input_tokens":21}}}`,
						`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"All "}}`,
						`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done."}}`, msgBlockStop,
						`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`, "[DONE]")
				} else {
					if len(history) != 4 {
						t.Errorf("wrong Chat replay length: %d", len(history))
						return
					}
					assistant := history[2].(map[string]any)
					call := assistant["tool_calls"].([]any)[0].(map[string]any)
					result := history[3].(map[string]any)
					if assistant["role"] != "assistant" || call["id"] != "cave-write" || call["function"].(map[string]any)["arguments"] != draftWrite ||
						result["role"] != "tool" || result["tool_call_id"] != call["id"] || result["content"] != `{"ok":true}` {
						t.Errorf("bad Chat call and result pair: %+v", history)
					}
					fmt.Fprint(w, "data: {\"choices\":\r\ndata: [{\"index\":0,\"delta\":{\"content\":\"All \"}}]}\r\n\r\n")
					sendFrames(w, `{"choices":[{"index":0,"delta":{"content":"done."}}]}`,
						`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":21,"completion_tokens":2}}`, "[DONE]")
				}
			}))
			defer srv.Close()
			p := fixtureProvider(srv, protocol)
			var usages []Usage
			wrapped := providerFunc(func(ctx context.Context, h []Message, out func(string) error) (Turn, error) {
				turn, err := p.Turn(ctx, h, out)
				if turn.Usage != nil {
					usages = append(usages, *turn.Usage)
				}
				return turn, err
			})
			commits := 0
			files := map[string]string{"index.html": "original"}
			var deltas []string
			text, err := Run(context.Background(), wrapped, userHistory("change index"), files, func(draft map[string]string) error {
				commits++
				if requests.Load() != 1 || draft["index.html"] != "new" {
					t.Fatalf("bad snapshot or commit order: %v", draft)
				}
				return nil
			}, func(s string) error { deltas = append(deltas, s); return nil })
			if err != nil || text != "All done." || len(deltas) != 2 || commits != 1 || requests.Load() != 2 || files["index.html"] != "original" {
				t.Fatalf("Run = %q, %v; deltas %v, commits %d, requests %d", text, err, deltas, commits, requests.Load())
			}
			cost := ""
			if protocol == "openrouter" {
				cost = "0.000005123456789123456789"
			}
			if len(usages) != 2 || usages[0] != (Usage{PromptTokens: 13, CompletionTokens: 18, Cost: cost}) || usages[1] != (Usage{PromptTokens: 21, CompletionTokens: 2}) {
				t.Fatalf("incorrect normalized usage: %+v", usages)
			}
		})
	}
}

func TestHTTPProviderInvalidTurnNeverCommits(t *testing.T) {
	msgPrefix := []string{msgStart, msgToolStart, msgToolArg1, msgToolArg2, msgBlockStop}
	chatPrefix := []string{chatToolArg1, chatToolArg2}
	for _, test := range []struct {
		name, protocol string
		frames         []string
		tail           string
	}{
		{"missing-message-stop", "messages", append(msgPrefix, msgToolFinish), ""},
		{"missing-block-stop", "messages", []string{msgStart, msgToolStart, msgToolArg1, msgToolArg2, msgToolFinish, msgStop}, ""},
		{"messages-bad-json", "messages", []string{msgStart, msgToolStart, msgToolArg1, msgBlockStop, msgToolFinish, msgStop}, ""},
		{"messages-null-arg-fragment", "messages", []string{msgStart, msgToolStart, msgToolArg1, msgToolArg2, `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":null}}`, msgBlockStop, msgToolFinish, msgStop}, ""},
		{"messages-length", "messages", append(msgPrefix, `{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`, msgStop), ""},
		{"messages-reasoning", "messages", append(msgPrefix, `{"type":"content_block_start","index":1,"content_block":{"type":"thinking"}}`, `{"type":"content_block_stop","index":1}`, msgToolFinish, msgStop), ""},
		{"unframed-done", "chat", append(chatPrefix, chatToolFinish), "data: [DONE]\n"},
		{"missing-done", "chat", append(chatPrefix, chatToolFinish, chatUsageEvent), ""},
		{"wrong-event-done", "chat", append(chatPrefix, chatToolFinish), "event: ping\ndata: [DONE]\n\n"},
		{"ambiguous-stop", "chat", append(chatPrefix, `{"choices":[{"delta":{},"finish_reason":"length","FINISH_REASON":"tool_calls"}]}`, "[DONE]"), ""},
		{"null-chat-args", "chat", append(chatPrefix, `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":null}}]}}]}`, chatToolFinish, "[DONE]"), ""},
		{"missing-finish", "chat", append(chatPrefix, "[DONE]"), ""},
		{"chat-bad-json", "chat", []string{chatToolArg1, chatToolFinish, "[DONE]"}, ""},
		{"chat-bad-frame", "chat", append(chatPrefix, `{"choices":[`, chatToolFinish, "[DONE]"), ""},
		{"chat-length", "openrouter", append(chatPrefix, `{"choices":[{"index":0,"finish_reason":"length"}]}`, chatUsageEvent, "[DONE]"), ""},
		{"chat-reasoning", "chat", append(chatPrefix, `{"choices":[{"index":0,"delta":{"reasoning_content":"private"}}]}`, chatToolFinish, "[DONE]"), ""},
		{"chat-error-after-finish", "openrouter", append(chatPrefix, chatToolFinish, `{"error":{"message":"interrupted"}}`, "[DONE]"), ""},
		{"unknown-tool", "chat", []string{strings.Replace(chatToolArg1, `"apply"`, `"shell"`, 1), chatToolArg2, chatToolFinish, "[DONE]"}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				sendFrames(w, test.frames...)
				fmt.Fprint(w, test.tail)
			}))
			defer srv.Close()
			_, err := Run(context.Background(), fixtureProvider(srv, test.protocol), userHistory("change"), nil, noCommit(t), func(text string) error {
				t.Fatalf("unexpected visible text %q", text)
				return nil
			})
			if err == nil || requests.Load() != 1 {
				t.Fatalf("error %v, requests %d", err, requests.Load())
			}
		})
	}
}

func TestHTTPProviderUsageAndReasoningSeparation(t *testing.T) {
	for _, test := range []struct {
		name, protocol string
		frames         []string
		want           *Usage
		failure        bool
	}{
		{"messages-reasoning-text-only", "messages", []string{
			msgStart, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"private"}}`, msgBlockStop,
			`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"visible"}}`,
			`{"type":"content_block_stop","index":1}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, msgStop,
		}, nil, false},
		{"messages-only-interim-usage", "messages", []string{
			msgStart,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"visible"}}`, msgBlockStop,
			`{"type":"message_delta","delta":{},"usage":{"output_tokens":2}}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, msgStop,
		}, nil, false},
		{"chat-reasoning-text-only", "chat", []string{`{"choices":[{"delta":{"content":"visible","reasoning_content":"private"},"finish_reason":"stop"}]}`, "[DONE]"}, nil, false},
		{"missing-count", "openrouter", []string{`{"choices":[{"delta":{"content":"visible"},"finish_reason":"stop"}],"usage":{"completion_tokens":0,"cost":0}}`, "[DONE]"}, &Usage{PromptTokens: -1, Cost: "0"}, false},
		{"chat-reported-usage-without-terminal", "openrouter", []string{chatToolArg1, chatToolArg2, chatToolFinish, chatUsageEvent}, &Usage{PromptTokens: 13, CompletionTokens: 18, Cost: "0.000005123456789123456789"}, true},
		{"messages-reported-usage-without-terminal", "messages", []string{msgStart, msgToolStart, msgToolArg1, msgToolArg2, msgBlockStop, msgToolFinish}, &Usage{PromptTokens: 13, CompletionTokens: 18}, true},
		{"zero-count-and-cost", "openrouter", []string{`{"choices":[{"delta":{"content":"visible"},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"cost":0}}`, "[DONE]"}, &Usage{Cost: "0"}, false},
		{"finalized-failure", "openrouter", []string{chatToolArg1, chatToolFinish, chatUsageEvent, "[DONE]"}, &Usage{PromptTokens: 13, CompletionTokens: 18, Cost: "0.000005123456789123456789"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { sendFrames(w, test.frames...) }))
			defer srv.Close()
			var out strings.Builder
			turn, err := fixtureProvider(srv, test.protocol).Turn(context.Background(), userHistory("change"), func(s string) error { out.WriteString(s); return nil })
			if test.failure {
				if err == nil || len(turn.Calls) != 0 || turn.Text != "" || out.Len() != 0 {
					t.Fatalf("invalid failure: %+v, %v", turn, err)
				}
			} else if err != nil || turn.Text != "visible" || out.String() != turn.Text {
				t.Fatalf("incorrect visible output: %+v, %v", turn, err)
			}
			if (turn.Usage == nil) != (test.want == nil) || (turn.Usage != nil && *turn.Usage != *test.want) {
				t.Fatalf("usage = %+v; want %+v", turn.Usage, test.want)
			}
		})
	}
}

func TestHTTPProviderDoesNotRedirectOrRetry(t *testing.T) {
	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.Header().Set("Location", "/never")
				w.WriteHeader(code)
			}))
			defer srv.Close()
			_, err := fixtureProvider(srv, "chat").Turn(context.Background(), userHistory("change"), nil)
			if err == nil || requests.Load() != 1 {
				t.Fatalf("error %v, requests %d", err, requests.Load())
			}
		})
	}
}

func TestHTTPProviderCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sendFrames(w, `{"choices":[{"delta":{"content":"start"}}]}`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	_, err := fixtureProvider(srv, "chat").Turn(ctx, userHistory("change"), func(string) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want canceled", err)
	}
}

func fixtureProvider(srv *httptest.Server, protocol string) HTTPProvider {
	return HTTPProvider{Client: srv.Client(), URL: srv.URL, Key: "test-key", Model: "fixture", Protocol: protocol, MaxTokens: 1000, OpenRouterUpstream: "fixture-upstream"}
}
