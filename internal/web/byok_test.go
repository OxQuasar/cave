package web

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/store"
)

func TestOpenAIKeySessionLifecycle(t *testing.T) {
	var keys aiCredentials
	owner := sessionInfo{hash: sha256.Sum256([]byte("session one")), expires: time.Now().UTC().Add(time.Minute)}
	other := sessionInfo{hash: sha256.Sum256([]byte("session two")), expires: owner.expires}
	t.Cleanup(func() { keys.remove(owner.hash) })
	if !keys.save(owner, aiCredential{kind: openAIKey, value: "sk-proj-first-fixture"}) {
		t.Fatal("did not save the key")
	}
	key, first := keys.get(owner)
	if key.value != "sk-proj-first-fixture" || first == defaultChatProvider || strings.Contains(first, key.value) {
		t.Fatal("key or independent selection version missing")
	}
	if key, selection := keys.get(other); key.value != "" || selection != defaultChatProvider {
		t.Fatal("a different session inherited the key")
	}
	if !keys.save(owner, aiCredential{kind: openAIKey, value: "sk-proj-second-fixture"}) {
		t.Fatal("did not replace the key")
	}
	if key, selection := keys.get(owner); key.value != "sk-proj-second-fixture" || selection == first {
		t.Fatal("a replacement did not invalidate the old selection")
	}
	expired := owner
	expired.expires = time.Now().UTC().Add(-time.Second)
	if key, _ := keys.get(expired); key.value != "" || keys.save(expired, aiCredential{kind: openAIKey, value: "sk-proj-expired-fixture"}) {
		t.Fatal("expired session could use or set a key")
	}
	keys.remove(owner.hash)
	if key, selection := keys.get(owner); key.value != "" || selection != defaultChatProvider {
		t.Fatal("removal did not restore the default provider")
	}
}

type turnFunc func(context.Context, ai.Request) (ai.Turn, error)

func (f turnFunc) Turn(ctx context.Context, req ai.Request) (ai.Turn, error) { return f(ctx, req) }

func TestOpenAIRunRechecksSelection(t *testing.T) {
	var keys aiCredentials
	s := sessionInfo{hash: sha256.Sum256([]byte("run session")), expires: time.Now().UTC().Add(time.Minute)}
	keys.save(s, aiCredential{kind: openAIKey, value: "sk-proj-run-fixture"})
	t.Cleanup(func() { keys.remove(s.hash) })
	_, selected := keys.get(s)
	calls := 0
	p := credentialRun{selection: selected, resolve: func(context.Context) (aiCredential, string, error) {
		c, version := keys.get(s)
		return c, version, nil
	}, newProvider: func(c aiCredential) ai.Provider {
		if c.value != "sk-proj-run-fixture" || c.kind != openAIKey {
			t.Fatal("wrong key reached the provider")
		}
		return turnFunc(func(context.Context, ai.Request) (ai.Turn, error) {
			calls++
			return ai.Turn{}, nil
		})
	}}
	if _, err := p.Turn(context.Background(), ai.Request{}); err != nil || calls != 1 {
		t.Fatalf("first turn: %v; calls=%d", err, calls)
	}
	keys.save(s, aiCredential{kind: openAIKey, value: "sk-proj-replacement-fixture"})
	if _, err := p.Turn(context.Background(), ai.Request{}); !errors.Is(err, ai.ErrCredentialChanged) || calls != 1 {
		t.Fatalf("stale turn: %v; calls=%d", err, calls)
	}
	_, p.selection = keys.get(s)
	keys.remove(s.hash)
	if _, err := p.Turn(context.Background(), ai.Request{}); !errors.Is(err, ai.ErrCredentialChanged) || calls != 1 {
		t.Fatalf("removed-key turn: %v; calls=%d", err, calls)
	}
}

func TestOpenAIKeyExpiresFromMemory(t *testing.T) {
	var keys aiCredentials
	s := sessionInfo{hash: sha256.Sum256([]byte("expiring")), expires: time.Now().UTC().Add(50 * time.Millisecond)}
	if !keys.save(s, aiCredential{kind: openAIKey, value: "sk-proj-expiring-fixture"}) {
		t.Fatal("did not save an unexpired key")
	}
	t.Cleanup(func() { keys.remove(s.hash) })
	for until := time.Now().UTC().Add(time.Second); time.Now().UTC().Before(until); {
		keys.mu.Lock()
		remaining := len(keys.entries)
		keys.mu.Unlock()
		if remaining == 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("expired key was not purged without a request")
}

func TestKeyFormsDoNotEchoOrAcceptUnexpectedCredentials(t *testing.T) {
	a := &app{}
	s := sessionInfo{hash: sha256.Sum256([]byte("verified")), expires: time.Now().UTC().Add(time.Minute)}
	t.Cleanup(func() { a.credentials.remove(s.hash) })
	user := store.User{ID: "example"}
	const key, antKey = "sk-proj-do-not-echo-fixture", "sk-ant-api03-do-not-echo-fixture"
	for _, tc := range []struct {
		name, path string
		form       url.Values
	}{
		{"query only", openAIKeyPath + "?api_key=" + key, url.Values{}},
		{"duplicate", openAIKeyPath, url.Values{"api_key": {key, key}}},
		{"oauth", openAIKeyPath, url.Values{"api_key": {"eyJ-example.token"}}},
		{"admin", openAIKeyPath, url.Values{"api_key": {"sk-admin-test"}}},
		{"anthropic key as openai", openAIKeyPath, url.Values{"api_key": {antKey}}},
		{"multiline", openAIKeyPath, url.Values{"api_key": {key + "\r\ninjected"}}},
		{"oversized", openAIKeyPath, url.Values{"api_key": {"sk-" + strings.Repeat("x", 513)}}},
		{"anthropic openai key", anthropicKeyPath, url.Values{"anthropic_key": {key}}},
		{"anthropic oauth", anthropicKeyPath, url.Values{"anthropic_key": {"sk-ant-oat01-subscription"}}},
		{"anthropic admin", anthropicKeyPath, url.Values{"anthropic_key": {"sk-ant-admin01-test"}}},
		{"anthropic duplicate", anthropicKeyPath, url.Values{"anthropic_key": {antKey, antKey}}},
		{"DeepSeek query only", personalPath + "/deepseek-key?deepseek_key=sk-do-not-echo", url.Values{}},
		{"DeepSeek OAuth", personalPath + "/deepseek-key", url.Values{"deepseek_key": {"eyJ-example.token"}}},
		{"DeepSeek mistaken OpenAI project key", personalPath + "/deepseek-key", url.Values{"deepseek_key": {key}}},
		{"DeepSeek malformed", personalPath + "/deepseek-key", url.Values{"deepseek_key": {"sk-do-not-echo\nother"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r = r.WithContext(context.WithValue(r.Context(), sessionContextKey{}, s))
			w := httptest.NewRecorder()
			switch r.URL.Path {
			case anthropicKeyPath:
				a.saveAnthropicKey(w, r, user)
			case personalPath + "/deepseek-key":
				a.saveDeepSeekKey(w, r, user)
			default:
				a.saveOpenAIKey(w, r, user)
			}
			if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "do-not-echo") || strings.Contains(w.Header().Get("Location"), "do-not-echo") || w.Header().Get("Set-Cookie") != "" {
				t.Fatalf("unexpected form response: HTTP %d", w.Code)
			}
			if got, _ := a.credentials.get(s); got.value != "" {
				t.Fatal("a rejected form saved a credential")
			}
		})
	}
}

func TestProviderForEachCredentialKind(t *testing.T) {
	for _, tc := range []struct {
		c    aiCredential
		want any
	}{
		{aiCredential{kind: openAIKey, value: "sk-proj-x"}, ai.OpenAIProvider{}},
		{aiCredential{kind: codexToken, value: "a.b.c"}, ai.OpenAIProvider{}},
		{aiCredential{kind: anthropicKey, value: "sk-ant-api03-x"}, ai.AnthropicProvider{}},
		{aiCredential{kind: deepSeekKey, value: "sk-fixture", model: ai.DeepSeekModels[0]}, ai.AnthropicProvider{}},
	} {
		got := providerFor(tc.c)
		switch p := got.(type) {
		case ai.OpenAIProvider:
			if _, ok := tc.want.(ai.OpenAIProvider); !ok || p.Key != tc.c.value || (tc.c.kind == codexToken) != strings.Contains(p.URL, "codex") {
				t.Fatalf("%s: wrong OpenAI provider %+v", tc.c.kind, p.URL)
			}
		case ai.AnthropicProvider:
			if _, ok := tc.want.(ai.AnthropicProvider); !ok || p.Key != tc.c.value {
				t.Fatalf("%s: wrong Anthropic provider", tc.c.kind)
			}
			if tc.c.kind == deepSeekKey && (p.URL != ai.DeepSeekBaseURL+"/v1/messages" || p.Model != "deepseek-flash" || p.Thinking != "disabled") {
				t.Fatal("wrong DeepSeek endpoint, model, or thinking mode")
			}
		default:
			t.Fatalf("%s: unexpected provider %T", tc.c.kind, got)
		}
	}
}

func TestParseTokens(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "250000": 250000, "500K": 500000, " 2.5m ": 2500000, "1k": 1000, "0": 0} {
		if got, ok := parseTokens(in); !ok || got != want {
			t.Errorf("parseTokens(%q) = %d, %v; want %d", in, got, ok, want)
		}
	}
	for _, bad := range []string{"lots", "-5", "2G", "1e30", "NaN"} {
		if _, ok := parseTokens(bad); ok {
			t.Errorf("parseTokens(%q) accepted", bad)
		}
	}
}
