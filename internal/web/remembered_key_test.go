package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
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
	encrypted := c.seal("owner", openAIKey, key)
	if bytes.Equal(encrypted, c.seal("owner", openAIKey, key)) || bytes.Contains(encrypted, []byte(key)) {
		t.Fatal("expected randomized ciphertext, not the API key")
	}
	if got, err := c.open("owner", openAIKey, encrypted); got != key || err != nil {
		t.Fatal("could not decrypt owner's key")
	}
	if _, err := c.open("other", openAIKey, encrypted); err == nil {
		t.Fatal("another member's ciphertext was accepted")
	}
	if _, err := c.open("owner", anthropicKey, encrypted); err == nil {
		t.Fatal("ciphertext for another provider was accepted")
	}
	encrypted[len(encrypted)-1] ^= 1
	if _, err := c.open("owner", openAIKey, encrypted); err == nil {
		t.Fatal("modified ciphertext was accepted")
	}
	legacy := c.aead.Seal(nil, nil, []byte(key), []byte("cave:remembered-deepseek:v1:owner"))
	if got, err := c.open("owner", deepSeekKey, legacy); got != key || err != nil {
		t.Fatal("could not read an existing DeepSeek key")
	}
}

func TestRememberedCredentialsPostgreSQL(t *testing.T) {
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
	const openKey, antKey = "sk-proj-remember-fixture", "sk-ant-api03-remember-fixture"
	codexExpiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	codexJWT := func(exp time.Time) string {
		payload := fmt.Sprintf(`{"exp":%d,"https://api.openai.com/auth":{"chatgpt_account_id":"codex-test-account"}}`, exp.Unix())
		return "fixture." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".signature"
	}
	codex := codexJWT(codexExpiry)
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
		if w.Code != status {
			t.Fatalf("%s %s: got HTTP %d, want %d", method, path, w.Code, status)
		}
		response := w.Body.String() + w.Header().Get("Set-Cookie") + w.Header().Get("Location")
		for _, secret := range []string{key, openKey, antKey, codex} {
			if strings.Contains(response, secret) {
				t.Fatalf("%s %s exposed the credential", method, path)
			}
		}
		return w.Body.String()
	}
	get := func(cookie string) string { return request(cookie, "GET", aiSettings, nil, 200) }
	first, firstHash, u := login(email)
	other, otherHash, otherUser := login(otherEmail)
	form := url.Values{"deepseek_key": {key}, "remember": {"yes"}}
	if settings := get(first); strings.Count(settings, `name="remember" value="yes"`) != 4 || strings.Contains(settings, " checked") {
		t.Fatal("remember option is missing or checked by default")
	}
	request("", "POST", keyPath, form, 401)
	request(first, "POST", keyPath, form, 303)
	if !strings.Contains(get(first), savedLabel) || strings.Contains(get(other), savedLabel) {
		t.Fatal("remembered key visibility is incorrect")
	}
	info, err := st.RememberedCredential(ctx, u.ID)
	if err != nil || info.Version == "" || info.Kind != string(deepSeekKey) || !info.ExpiresAt.IsZero() {
		t.Fatal("wrong saved DeepSeek credential metadata", err)
	}
	version := info.Version
	_, stored, err := st.RememberedCiphertext(ctx, u.ID, version, firstHash, time.Now().UTC())
	if err != nil || len(stored) == 0 || bytes.Contains(stored, []byte(key)) {
		t.Fatal("key wasn't stored encrypted", err)
	}
	if _, _, err := st.RememberedCiphertext(ctx, u.ID, version, otherHash, time.Now().UTC()); !errors.Is(err, store.ErrNotFound) {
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
	if home := request(second, "GET", personalPath+"?view=draft", nil, 200); !strings.Contains(home, `data-ai-selection="`+selection+`"`) {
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
	if settings := get(second); !strings.Contains(settings, "another credential is active") || !strings.Contains(settings, `action="`+keyPath+`/remove"`) || !strings.Contains(settings, `name="saved_version" value="`+version+`"`) {
		t.Fatal("the saved key cannot be removed while a session credential overrides it")
	}
	request(second, "POST", keyPath+"/remove", url.Values{"saved_version": {version}}, 303)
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
	if remaining, err := st.RememberedCredential(ctx, u.ID); err != nil || remaining.Version != "" {
		t.Fatal("unchecked replacement left a saved key", err)
	}

	request(second, "POST", codexTokenPath, url.Values{"codex_token": {"refresh-token-fixture"}, "remember": {"yes"}}, 400)
	request(second, "POST", codexTokenPath, url.Values{"codex_token": {codexJWT(time.Now().UTC().Add(-time.Minute))}, "remember": {"yes"}}, 400)
	for _, tc := range []struct {
		kind                       credentialKind
		path, field, secret, label string
		expiry                     time.Time
	}{
		{openAIKey, openAIKeyPath, "api_key", openKey, "OpenAI API key", time.Time{}},
		{anthropicKey, anthropicKeyPath, "anthropic_key", antKey, "Anthropic API key", time.Time{}},
		{codexToken, codexTokenPath, "codex_token", codex, "Codex access token", codexExpiry},
	} {
		request(second, "POST", tc.path, url.Values{tc.field: {tc.secret}, "remember": {"yes"}}, 303)
		info, err := st.RememberedCredential(ctx, u.ID)
		if err != nil || info.Kind != string(tc.kind) || !info.ExpiresAt.Equal(tc.expiry) || info.Version == "" {
			t.Fatalf("%s: wrong remembered credential info: %v", tc.kind, err)
		}
		if _, _, err := a.turnCredential(ctx, s, u.ID, selection); !errors.Is(err, ai.ErrCredentialChanged) {
			t.Fatalf("%s: replaced credential remained usable: %v", tc.kind, err)
		}
		selection = rememberedSelectionPrefix + info.Version
		h = New(st, config)
		if settings := get(second); !strings.Contains(settings, "Your "+tc.label+" is saved to your account.") {
			t.Fatalf("%s: saved label missing after restart", tc.kind)
		}
		got, current, err := a.turnCredential(ctx, s, u.ID, selection)
		if err != nil || got.value != tc.secret || got.kind != tc.kind || current != selection {
			t.Fatalf("%s: saved credential did not resolve: %v", tc.kind, err)
		}
		if tc.kind == codexToken && (got.account != "codex-test-account" || !got.expires.Equal(codexExpiry)) {
			t.Fatal("saved Codex claims were not recovered for the model call")
		}
	}
	request(second, "POST", anthropicKeyPath+"/remove", nil, 303)
	request(second, "POST", codexTokenPath+"/remove", nil, 303) // Stale session-only form.
	request(second, "POST", codexTokenPath+"/remove", url.Values{"saved_version": {version}}, 409)
	if _, _, err := a.turnCredential(ctx, s, u.ID, selection); err != nil {
		t.Fatal("a stale or unrelated removal affected the remembered token", err)
	}

	past := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	if err := st.SetRememberedCredential(ctx, u.ID, string(codexToken), past, c.seal(u.ID, codexToken, codexJWT(past))); err != nil {
		t.Fatal(err)
	}
	info, err = st.RememberedCredential(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	selection = rememberedSelectionPrefix + info.Version
	if settings := get(second); !strings.Contains(settings, "Your Codex access token expired.") || !strings.Contains(settings, `action="`+codexTokenPath+`/remove"`) || strings.Contains(settings, `name="model"`) {
		t.Fatal("expired saved token is not shown as expired and removable")
	}
	if _, _, err := a.turnCredential(ctx, s, u.ID, selection); !errors.Is(err, ai.ErrCredentialChanged) {
		t.Fatal("expired saved token was still usable", err)
	}
	request(second, "POST", codexTokenPath+"/remove", url.Values{"saved_version": {info.Version}}, 303)
	if info, err := st.RememberedCredential(ctx, u.ID); err != nil || info.Version != "" {
		t.Fatal("removal left a saved Codex token", err)
	}
}
