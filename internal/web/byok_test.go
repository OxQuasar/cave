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
	var keys openAIKeys
	owner := sessionInfo{hash: sha256.Sum256([]byte("session one")), expires: time.Now().UTC().Add(time.Minute)}
	other := sessionInfo{hash: sha256.Sum256([]byte("session two")), expires: owner.expires}
	t.Cleanup(func() { keys.remove(owner.hash) })
	if !keys.save(owner, openAICredential{value: "sk-proj-first-fixture"}) {
		t.Fatal("did not save the key")
	}
	key, first := keys.get(owner)
	if key.value != "sk-proj-first-fixture" || first == defaultChatProvider || strings.Contains(first, key.value) {
		t.Fatal("key or independent selection version missing")
	}
	if key, selection := keys.get(other); key.value != "" || selection != defaultChatProvider {
		t.Fatal("a different session inherited the key")
	}
	if !keys.save(owner, openAICredential{value: "sk-proj-second-fixture"}) {
		t.Fatal("did not replace the key")
	}
	if key, selection := keys.get(owner); key.value != "sk-proj-second-fixture" || selection == first {
		t.Fatal("a replacement did not invalidate the old selection")
	}
	expired := owner
	expired.expires = time.Now().UTC().Add(-time.Second)
	if key, _ := keys.get(expired); key.value != "" || keys.save(expired, openAICredential{value: "sk-proj-expired-fixture"}) {
		t.Fatal("expired session could use or set a key")
	}
	keys.remove(owner.hash)
	if key, selection := keys.get(owner); key.value != "" || selection != defaultChatProvider {
		t.Fatal("removal did not restore the default provider")
	}
}

type turnFunc func(context.Context, []ai.Message, func(string) error) (ai.Turn, error)

func (f turnFunc) Turn(ctx context.Context, h []ai.Message, text func(string) error) (ai.Turn, error) {
	return f(ctx, h, text)
}

func TestOpenAIRunRechecksSelection(t *testing.T) {
	var keys openAIKeys
	s := sessionInfo{hash: sha256.Sum256([]byte("run session")), expires: time.Now().UTC().Add(time.Minute)}
	keys.save(s, openAICredential{value: "sk-proj-run-fixture"})
	t.Cleanup(func() { keys.remove(s.hash) })
	_, selected := keys.get(s)
	calls := 0
	p := openAIRun{keys: &keys, session: s, selection: selected, newProvider: func(key string) ai.Provider {
		if key != "sk-proj-run-fixture" {
			t.Fatal("wrong key reached the provider")
		}
		return turnFunc(func(context.Context, []ai.Message, func(string) error) (ai.Turn, error) {
			calls++
			return ai.Turn{}, nil
		})
	}}
	if _, err := p.Turn(context.Background(), nil, nil); err != nil || calls != 1 {
		t.Fatalf("first turn: %v; calls=%d", err, calls)
	}
	keys.save(s, openAICredential{value: "sk-proj-replacement-fixture"})
	if _, err := p.Turn(context.Background(), nil, nil); !errors.Is(err, ai.ErrCredentialChanged) || calls != 1 {
		t.Fatalf("stale turn: %v; calls=%d", err, calls)
	}
	_, p.selection = keys.get(s)
	keys.remove(s.hash)
	if _, err := p.Turn(context.Background(), nil, nil); !errors.Is(err, ai.ErrCredentialChanged) || calls != 1 {
		t.Fatalf("removed-key turn: %v; calls=%d", err, calls)
	}
}

func TestOpenAIKeyExpiresFromMemory(t *testing.T) {
	var keys openAIKeys
	s := sessionInfo{hash: sha256.Sum256([]byte("expiring")), expires: time.Now().UTC().Add(50 * time.Millisecond)}
	if !keys.save(s, openAICredential{value: "sk-proj-expiring-fixture"}) {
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

func TestOpenAIKeyFormDoesNotEchoOrAcceptUnexpectedCredentials(t *testing.T) {
	a := &app{}
	s := sessionInfo{hash: sha256.Sum256([]byte("verified")), expires: time.Now().UTC().Add(time.Minute)}
	t.Cleanup(func() { a.openAIKeys.remove(s.hash) })
	user := store.User{ID: "example"}
	const key = "sk-proj-do-not-echo-fixture"
	for _, tc := range []struct {
		name, path string
		form       url.Values
		want       int
	}{
		{"query only", openAIKeyPath + "?api_key=" + key, url.Values{}, http.StatusBadRequest},
		{"duplicate", openAIKeyPath, url.Values{"api_key": {key, key}}, http.StatusBadRequest},
		{"oauth", openAIKeyPath, url.Values{"api_key": {"eyJ-example.token"}}, http.StatusBadRequest},
		{"admin", openAIKeyPath, url.Values{"api_key": {"sk-admin-test"}}, http.StatusBadRequest},
		{"multiline", openAIKeyPath, url.Values{"api_key": {key + "\r\ninjected"}}, http.StatusBadRequest},
		{"oversized", openAIKeyPath, url.Values{"api_key": {"sk-" + strings.Repeat("x", 513)}}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r = r.WithContext(context.WithValue(r.Context(), sessionContextKey{}, s))
			w := httptest.NewRecorder()
			a.saveOpenAIKey(w, r, user)
			if w.Code != tc.want || strings.Contains(w.Body.String(), key) || strings.Contains(w.Header().Get("Location"), key) || w.Header().Get("Set-Cookie") != "" {
				t.Fatalf("unexpected form response: HTTP %d", w.Code)
			}
			got, _ := a.openAIKeys.get(s)
			if tc.want == http.StatusSeeOther && got.value != key || tc.want != http.StatusSeeOther && got.value != "" {
				t.Fatal("session key state does not match form result")
			}
		})
	}
}
