package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/siwc"
	"github.com/OxQuasar/cave/internal/store"
)

const testChatGPTID = "urn:uuid:96c933e0-1a67-49e2-84b1-80b997317204"

func TestChatGPTLocalRoutes(t *testing.T) {
	for _, origin := range []string{"http://localhost:8080", "http://127.0.0.1:8080"} {
		callback, err := ChatGPTCallbackURL(origin)
		if err != nil || callback.String() != "http://127.0.0.1:8080"+chatGPTCallback {
			t.Fatalf("invalid callback for %s: %v (%v)", origin, callback, err)
		}
		h := New(nil, Config{AppURL: origin, ChatGPTHostID: testChatGPTID})
		for _, tc := range []struct {
			method, target, origin string
			want                   int
		}{
			{"POST", origin + chatGPTStart, "", 403},
			{"POST", origin + chatGPTDisconnect, "null", 403},
			{"POST", origin + chatGPTStart, "http://127.0.0.1:8081", 403},
			{"POST", "http://other.test" + chatGPTStart, origin, 404},
			{"POST", origin + chatGPTStart, origin, 401},
			{"GET", origin + chatGPTStart, "", 405},
			{"GET", "http://localhost:8080" + chatGPTCallback, "", 404},
			{"GET", "http://127.0.0.1:8081" + chatGPTCallback, "", 404},
			{"GET", "http://127.0.0.1:8080/personal//chatgpt/callback", "", 404},
			{"GET", "http://127.0.0.1:8080/personal/chatgpt/call%62ack", "", 404},
			{"HEAD", callback.String(), "", 405},
			{"GET", callback.String(), "", 400},
			{"GET", origin + chatGPTFinish, "", 401},
		} {
			r := httptest.NewRequest(tc.method, tc.target+"?code=never-echo-me", nil)
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want || w.Header().Get("Referrer-Policy") != "no-referrer" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") ||
				w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), "never-echo-me") {
				t.Errorf("%s %s: HTTP %d, want %d; headers %v", tc.method, tc.target, w.Code, tc.want, w.Header())
			}
		}
	}
	for _, origin := range []string{"https://localhost:8080", "https://cave.example", "http://127.1:8080", "http://localhost.evil.test:8080"} {
		if _, err := ChatGPTCallbackURL(origin); err == nil {
			t.Errorf("enabled OAuth for %s", origin)
		}
	}
	off := New(nil, Config{AppURL: "http://localhost:8080"})
	w := httptest.NewRecorder()
	off.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:8080"+chatGPTCallback, nil))
	if w.Code != 404 {
		t.Fatal("disabled callback is reachable")
	}
}

func TestChatGPTStateIsSingleUseAndSessionBound(t *testing.T) {
	owner := sessionInfo{hash: sha256.Sum256([]byte("owner")), expires: time.Now().UTC().Add(time.Minute)}
	other := sessionInfo{hash: sha256.Sum256([]byte("different session")), expires: owner.expires}
	attempt := siwc.NewAttempt()
	p := &chatGPTAttempt{attempt: attempt, session: owner.hash, expires: owner.expires, timer: time.NewTimer(time.Minute)}
	t.Cleanup(func() { p.timer.Stop() })
	a := &app{chatGPTAttempts: map[string]*chatGPTAttempt{attempt.State: p}}
	validQuery := url.Values{"code": {"fixture-code"}, "client_id": {"oaiapp_fixture"}}
	if a.stageChatGPT(siwc.NewAttempt().State, validQuery) || !a.stageChatGPT(attempt.State, validQuery) || a.stageChatGPT(attempt.State, validQuery) {
		t.Fatal("wrong state accepted, correct state rejected, or second callback accepted")
	}
	if got, _, _, _ := a.takeChatGPT(attempt.State, other); got != nil {
		t.Fatal("another Cave session consumed the code")
	}
	if got, tx, code, id := a.takeChatGPT(attempt.State, owner); got != p || tx != attempt || code != "fixture-code" || id != "oaiapp_fixture" {
		t.Fatal("owner did not get the staged code and the original nonce/PKCE")
	}
	if got, _, _, _ := a.takeChatGPT(attempt.State, owner); got != nil || a.stageChatGPT(attempt.State, validQuery) || p.attempt != (siwc.Attempt{}) || p.code != "" {
		t.Fatal("attempt was reusable or retained secrets during exchange")
	}
}

func TestExpiredChatGPTPlanDoesNotSelectDefault(t *testing.T) {
	var keys openAIKeys
	s := sessionInfo{hash: sha256.Sum256([]byte("plan owner")), expires: time.Now().UTC().Add(time.Minute)}
	t.Cleanup(func() { keys.remove(s.hash) })
	if !keys.save(s, openAICredential{value: "fixture-token", model: "fixture-model", expires: time.Now().UTC().Add(50 * time.Millisecond)}) {
		t.Fatal("could not select plan")
	}
	_, selection := keys.get(s)
	purged := false
	for until := time.Now().UTC().Add(time.Second); time.Now().UTC().Before(until); time.Sleep(time.Millisecond) {
		keys.mu.Lock()
		purged = keys.entries[s.hash] != nil && keys.entries[s.hash].value == ""
		keys.mu.Unlock()
		if purged {
			break
		}
	}
	c, got := keys.get(s)
	if !purged || c.kind() != chatGPTPlanExpired || got != selection || got == defaultChatProvider {
		t.Fatal("plan token was not purged, or expiry fell back to the default provider")
	}
	run := openAIRun{keys: &keys, session: s, selection: selection}
	if _, err := run.Turn(context.Background(), nil, nil); !errors.Is(err, ai.ErrCredentialChanged) {
		t.Fatal("expired plan reached a provider")
	}
}

func TestChatGPTButtonScope(t *testing.T) {
	u := store.User{ID: "user"}
	shared := store.Page{Kind: "shared", ID: "board", Title: "Shared"}
	for _, tc := range []struct {
		name string
		data any
		want bool
	}{
		{"personal", personalView{ChatGPT: true}, true},
		{"personal", personalView{}, false},
		{"home", nil, false},
		{"login", nil, false},
		{"board", boardView{Page: shared, Admin: true}, false},
		{"editor", editorView{Page: shared, AIKind: chatGPTPlan}, false},
		{"proposals", proposalsView{Page: shared}, false},
	} {
		var b bytes.Buffer
		if err := templates.ExecuteTemplate(&b, tc.name, view{User: u, Data: tc.data}); err != nil {
			t.Fatal(err)
		}
		body := b.String()
		if tc.want != strings.Contains(body, `method="post" action="`+chatGPTStart+`"`) || tc.want != strings.Contains(body, "Continue with ChatGPT") {
			t.Errorf("button scope: %s, want visible=%t", tc.name, tc.want)
		}
		if tc.want && (!strings.Contains(body, "not to sign in to Cave") || !strings.Contains(body, `name="api_key"`) || !strings.Contains(body, `id="ai-settings"`)) {
			t.Error("private settings do not distinguish the two choices")
		}
	}
}
