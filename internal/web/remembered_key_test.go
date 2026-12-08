package web

import (
	"bytes"
	"context"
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

func TestRememberedKeyCipher(t *testing.T) {
	c, err := NewRememberedKeyCipher(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	const key = "sk-fixture"
	encrypted := c.seal("owner", key)
	if bytes.Equal(encrypted, c.seal("owner", key)) || bytes.Contains(encrypted, []byte(key)) {
		t.Fatal("expected randomized ciphertext, not the API key")
	}
	if got, err := c.open("owner", encrypted); got != key || err != nil {
		t.Fatal("could not decrypt owner's key")
	}
	if _, err := c.open("other", encrypted); err == nil {
		t.Fatal("another member's ciphertext was accepted")
	}
	encrypted[len(encrypted)-1] ^= 1
	if _, err := c.open("owner", encrypted); err == nil {
		t.Fatal("modified ciphertext was accepted")
	}
}

func TestRememberedDeepSeekPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const email = "owner@example.test"
	const otherEmail = "other@example.test"
	if err := st.SetRootAdmins(ctx, []string{email, otherEmail}); err != nil {
		t.Fatal(err)
	}
	login := func(email string) (string, []byte, store.User) {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := st.CreateLogin(ctx, email, hash, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, hash, hash, nil, now, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return cookie, hash, u
	}
	const origin = "https://cave.example"
	const keyPath = personalPath + "/deepseek-key"
	const key = "sk-remember-fixture-not-for-output"
	const savedLabel = "Your DeepSeek API key is saved to your account."
	c, err := NewRememberedKeyCipher(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	config := Config{AppURL: origin, RememberedKeys: c, DefaultAIProfile: "off",
		Chat: func(w http.ResponseWriter, r *http.Request, _ store.User, _ store.Thread, p ai.Provider, _ string) {
			if _, err := p.Turn(r.Context(), ai.Request{}); err != nil {
				t.Error("remembered-key chat turn failed", err)
				http.Error(w, "chat turn failed", 500)
				return
			}
			w.WriteHeader(204)
		},
		providerFor: func(c aiCredential) ai.Provider {
			if c.kind != deepSeekKey || c.value != key || c.model.ID != "deepseek-v4-pro" {
				t.Error("wrong key or model reached the provider")
			}
			return turnFunc(func(context.Context, ai.Request) (ai.Turn, error) {
				calls++
				return ai.Turn{}, nil
			})
		},
	}
	h := New(st, config)
	request := func(cookie, method, path string, form url.Values, status int) string {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || strings.Contains(w.Body.String()+w.Header().Get("Set-Cookie")+w.Header().Get("Location"), key) {
			t.Fatalf("%s %s: got HTTP %d, want %d, or key was exposed", method, path, w.Code, status)
		}
		return w.Body.String()
	}
	get := func(cookie string) string { return request(cookie, "GET", aiSettings, nil, 200) }
	first, firstHash, u := login(email)
	other, otherHash, otherUser := login(otherEmail)
	form := url.Values{"deepseek_key": {key}, "remember": {"yes"}}
	if settings := get(first); !strings.Contains(settings, `name="remember" value="yes"`) || strings.Contains(settings, " checked") {
		t.Fatal("remember option is missing or checked by default")
	}
	request("", "POST", keyPath, form, 401)
	request(first, "POST", keyPath, form, 303)
	if !strings.Contains(get(first), savedLabel) || strings.Contains(get(other), savedLabel) {
		t.Fatal("remembered key visibility is incorrect")
	}
	version, err := st.RememberedDeepSeekVersion(ctx, u.ID)
	if err != nil || version == "" {
		t.Fatal("no saved key version", err)
	}
	stored, err := st.RememberedDeepSeekKey(ctx, u.ID, version, firstHash, time.Now().UTC())
	if err != nil || bytes.Contains(stored, []byte(key)) {
		t.Fatal("key wasn't stored encrypted", err)
	}
	if _, err := st.RememberedDeepSeekKey(ctx, u.ID, version, otherHash, time.Now().UTC()); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("a different member's session could retrieve ciphertext", err)
	}
	request(first, "POST", "/logout", nil, 303)
	request(first, "POST", keyPath+"/remove", nil, 401)
	h = New(st, config) // New process, same database and configured encryption key.
	second, secondHash, _ := login(email)
	if !strings.Contains(get(second), savedLabel) {
		t.Fatal("key was not remembered after logout and restart")
	}
	request(second, "POST", personalPath+"/ai-model", url.Values{"model": {"deepseek-v4-pro"}}, 303)
	if !strings.Contains(get(second), `<option value="deepseek-v4-pro" selected>`) {
		t.Fatal("remembered key cannot switch models")
	}
	selection := rememberedSelectionPrefix + version
	if home := request(second, "GET", personalPath, nil, 200); !strings.Contains(home, `data-ai-selection="`+selection+`"`) {
		t.Fatal("My Home did not select the remembered key for chat")
	}
	page, err := st.PersonalPage(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := st.DefaultThread(ctx, page.ID, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", origin+threadPath(thread.ID)+"/run", strings.NewReader(`{"prompt":"Test remembered key"}`))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Cave-AI-Selection", selection)
	r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: second})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 204 || calls != 1 {
		t.Fatal("chat did not use the remembered key after restart")
	}
	// Exercise the per-turn checks with the former selection, as for an in-flight run.
	a := &app{store: st, config: config}
	var s sessionInfo
	copy(s.hash[:], secondHash)
	s.expires = time.Now().UTC().Add(time.Minute)
	if got, current, err := a.turnCredential(ctx, s, u.ID, selection); err != nil || got.value != key || current != selection {
		t.Fatal("remembered key did not resolve for a model call", err)
	}
	copy(s.hash[:], firstHash)
	if _, _, err := a.turnCredential(ctx, s, u.ID, selection); !errors.Is(err, ai.ErrCredentialChanged) {
		t.Fatal("logged-out session could still use the remembered key", err)
	}
	request(other, "POST", keyPath+"/remove", nil, 303)
	if !strings.Contains(get(second), savedLabel) || strings.Contains(get(other), savedLabel) || u.ID == otherUser.ID {
		t.Fatal("removing another member's own key affected this key")
	}
	request(second, "POST", openAIKeyPath, url.Values{"api_key": {"sk-proj-override-fixture"}}, 303)
	if settings := get(second); !strings.Contains(settings, "another credential is active") || !strings.Contains(settings, `action="`+keyPath+`/remove"`) {
		t.Fatal("the saved key cannot be removed while a session credential overrides it")
	}
	request(second, "POST", keyPath+"/remove", nil, 303)
	copy(s.hash[:], secondHash)
	if _, _, err := a.turnCredential(ctx, s, u.ID, selection); !errors.Is(err, ai.ErrCredentialChanged) {
		t.Fatal("removed key was still usable", err)
	}
	if settings := get(second); !strings.Contains(settings, "Your OpenAI API key is set") || strings.Contains(settings, "another credential is active") {
		t.Fatal("removal left the remembered key or affected the OpenAI session")
	}
	request(second, "POST", keyPath, form, 303)
	delete(form, "remember")
	request(second, "POST", keyPath, form, 303)
	if !strings.Contains(get(second), "Your DeepSeek API key is set for this session.") {
		t.Fatal("unchecked replacement did not become session-only")
	}
	if remaining, err := st.RememberedDeepSeekVersion(context.Background(), u.ID); err != nil || remaining != "" {
		t.Fatal("unchecked replacement left a saved key", err)
	}
}
