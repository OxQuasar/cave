package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/ai"
	"github.com/OxQuasar/cave/internal/siwc"
	"github.com/OxQuasar/cave/internal/store"
)

type chatGPTFixture struct {
	siwc.Client
	exchange func(context.Context, string, string, string, siwc.Attempt) (siwc.Grant, error)
}

func (f chatGPTFixture) Exchange(ctx context.Context, redirect, id, code string, a siwc.Attempt) (siwc.Grant, error) {
	return f.exchange(ctx, redirect, id, code, a)
}

func TestChatGPTPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const (
		origin      = "http://localhost:8080"
		callback    = "http://127.0.0.1:8080" + chatGPTCallback
		apiKey      = "sk-proj-siwc-fixture"
		planToken   = "fixture-bearer-do-not-echo"
		model       = "fixture-model"
		code        = "fixture-code-do-not-echo"
		issuerID    = "oaiapp_fixture"
		providerErr = "private-provider-denial-details"
	)
	id, err := st.ChatGPTHostID(ctx)
	if err != nil || !revisionID(id) || id[14] != '4' {
		t.Fatal("installation ID was not a UUIDv4", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if again, err := st.ChatGPTHostID(ctx); err != nil || again != id {
		t.Fatal("migration did not preserve installation ID", err)
	}
	if err := st.Seed(ctx, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	session := func(name string) (string, store.User) {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		login := []byte(name)
		if err := st.CreateLogin(ctx, "owner@example.test", login, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, login, hash, nil, now, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return cookie, u
	}
	ownerCookie, u := session("owner-fixture-login")
	otherCookie, otherUser := session("same-user-different-fixture-login")
	if u.ID != otherUser.ID {
		t.Fatal("fixture must test two sessions for the same user")
	}
	personal, err := st.PersonalPage(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := st.GetPageBySlug(ctx, "hacker-house")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, p := range []store.Page{personal, shared} {
		thread, err := st.DefaultThread(ctx, p.ID, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, threadPath(thread.ID)+"/run")
	}

	var authorize url.Values
	var beforeGrant func()
	var calls, defaults, apiTurns, planTurns int
	var denied bool
	var logs bytes.Buffer
	countTurn := func(calls *int) ai.Provider {
		return turnFunc(func(context.Context, []ai.Message, func(string) error) (ai.Turn, error) {
			(*calls)++
			return ai.Turn{}, nil
		})
	}
	h := New(st, Config{
		AppURL: origin, ChatGPTHostID: "urn:uuid:" + id, Log: slog.New(slog.NewTextHandler(&logs, nil)),
		chatGPTClient: chatGPTFixture{exchange: func(_ context.Context, redirect, gotID, gotCode string, a siwc.Attempt) (siwc.Grant, error) {
			calls++
			challenge := sha256.Sum256([]byte(a.Verifier))
			if redirect != callback || gotID != issuerID || gotCode != code || a.State != authorize.Get("state") || a.Nonce != authorize.Get("nonce") ||
				tokenEncoding.EncodeToString(challenge[:]) != authorize.Get("code_challenge") {
				t.Error("exchange did not use the initiating attempt")
			}
			if beforeGrant != nil {
				beforeGrant()
			}
			if denied {
				return siwc.Grant{}, errors.New(providerErr)
			}
			return siwc.Grant{Token: planToken, Model: model, Expires: time.Now().UTC().Add(time.Minute)}, nil
		}},
		openAIProvider: func(key string) ai.Provider {
			if key != apiKey {
				t.Error("unexpected API key")
			}
			return countTurn(&apiTurns)
		},
		chatGPTProvider: func(token, gotModel string) ai.Provider {
			if token != planToken || gotModel != model {
				t.Error("plan provider got wrong credential or model")
			}
			return countTurn(&planTurns)
		},
		Chat: func(w http.ResponseWriter, r *http.Request, _ store.User, _ store.Thread, override ai.Provider) {
			if override == nil {
				defaults++
			} else if _, err := override.Turn(r.Context(), nil, nil); err != nil {
				t.Error("chat override failed", err)
			}
			w.WriteHeader(http.StatusOK)
		},
	})
	request := func(method, target, cookie, selection, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		if strings.HasPrefix(target, "/") {
			target = origin + target
		}
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		if method == http.MethodPost {
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if strings.HasSuffix(r.URL.Path, "/run") {
				r.Header.Set("Content-Type", "application/json")
			}
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "cave_session", Value: cookie})
		}
		r.Header.Set("X-Cave-AI-Selection", selection)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: HTTP %d, want %d", method, r.URL.Path, w.Code, want)
		}
		for _, secret := range []string{planToken, code, apiKey, providerErr} {
			if strings.Contains(w.Body.String(), secret) || strings.Contains(w.Header().Get("Location"), secret) || strings.Contains(logs.String(), secret) {
				t.Fatal("OAuth or credential material leaked")
			}
		}
		return w
	}
	selection := func(cookie string) string {
		body := request("GET", personalPath, cookie, "", "", 200).Body.String()
		_, rest, ok := strings.Cut(body, `data-ai-selection="`)
		v, _, _ := strings.Cut(rest, `"`)
		if !ok || v == "" {
			t.Fatal("missing editor selection")
		}
		return v
	}
	start := func() string {
		w := request("POST", chatGPTStart, ownerCookie, "", "", 200)
		_, link, ok := strings.Cut(w.Body.String(), `id="chatgpt-authorize" href="`)
		raw, _, _ := strings.Cut(link, `"`)
		u, err := url.Parse(html.UnescapeString(raw))
		if !ok || err != nil || u.Scheme != "https" || u.Host != "auth.openai.com" || w.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("invalid authorization handoff", err)
		}
		authorize = u.Query()
		if authorize.Get("redirect_uri") != callback || authorize.Get("ext_agent_host_id") != "urn:uuid:"+id ||
			authorize.Get("nonce") == "" || authorize.Get("code_challenge_method") != "S256" {
			t.Fatal("missing callback or binding parameters")
		}
		return authorize.Get("state")
	}
	callbackFor := func(state string) string {
		return callback + "?" + url.Values{"state": {state}, "code": {code}, "client_id": {issuerID}, "next": {"https://other.test"}}.Encode()
	}
	handoff := func(state string) string {
		w := request("GET", callbackFor(state), "", "", "", 303)
		want := origin + chatGPTFinish + "?state=" + state
		if w.Header().Get("Location") != want || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Set-Cookie") != "" {
			t.Fatal("callback did not send a state-only trusted handoff")
		}
		return want
	}
	request("POST", openAIKeyPath, ownerCookie, "", "api_key="+apiKey, 303)
	keySelection := selection(ownerCookie)
	request("GET", callbackFor(siwc.NewAttempt().State), "", "", "", 400)
	state := start()
	finish := handoff(state)
	request("GET", callbackFor(state), "", "", "", 400)
	request("GET", finish, "", "", "", 401)
	request("GET", finish, otherCookie, "", "", 400)
	if calls != 0 || selection(ownerCookie) != keySelection {
		t.Fatal("callback exchanged a code without the initiating Cave session")
	}
	denied = true
	request("GET", finish, ownerCookie, "", "", 400)
	request("GET", finish, ownerCookie, "", "", 400)
	if calls != 1 || selection(ownerCookie) != keySelection {
		t.Fatal("failed exchange consumed the user's existing key or was replayed")
	}
	request("GET", callback+"?error=access_denied&error_description="+providerErr+"&state="+start(), "", "", "", 400)
	request("GET", callbackFor(authorize.Get("state")), "", "", "", 400)
	for _, path := range paths {
		request("POST", path, ownerCookie, keySelection, `{}`, 200)
	}
	denied = false
	finish = handoff(start())
	connected := request("GET", finish, ownerCookie, "", "", 303)
	if connected.Header().Get("Location") != personalPath+"?chatgpt=connected#ai-settings" || connected.Header().Get("Set-Cookie") != "" {
		t.Fatal("connecting changed Cave sign-in or did not return to settings")
	}
	planSelection := selection(ownerCookie)
	if planSelection == keySelection || planSelection == defaultChatProvider || selection(otherCookie) != defaultChatProvider {
		t.Fatal("connection was not a replacement scoped to the initiating session")
	}
	request("GET", finish, ownerCookie, "", "", 400)
	for _, path := range paths {
		request("POST", path, ownerCookie, keySelection, `{}`, 412)
		request("POST", path, ownerCookie, "", `{}`, 412)
		request("POST", path, ownerCookie, planSelection, `{}`, 200)
	}
	request("POST", openAIKeyPath+"/remove", ownerCookie, "", "", 303)
	if selection(ownerCookie) != planSelection {
		t.Fatal("stale Remove API key action disconnected ChatGPT")
	}
	finish = handoff(start())
	beforeGrant = func() { request("POST", chatGPTDisconnect, ownerCookie, "", "", 303) }
	request("GET", finish, ownerCookie, "", "", 400)
	request("GET", finish, ownerCookie, "", "", 400)
	request("POST", paths[0], ownerCookie, planSelection, `{}`, 412)
	if selection(ownerCookie) != defaultChatProvider {
		t.Fatal("disconnect did not select Cave's provider")
	}
	request("POST", openAIKeyPath, ownerCookie, "", "api_key="+apiKey, 303)
	finish = handoff(start())
	beforeGrant = func() { request("POST", openAIKeyPath+"/remove", ownerCookie, "", "", 303) }
	request("GET", finish, ownerCookie, "", "", 400)
	if selection(ownerCookie) != defaultChatProvider {
		t.Fatal("a pending connection overwrote the user's explicit switch to default")
	}
	finish = handoff(start())
	beforeGrant = func() { request("POST", "/logout", ownerCookie, "", "", 303) }
	request("GET", finish, ownerCookie, "", "", 400)
	request("GET", finish, ownerCookie, "", "", 401)
	if defaults != 0 || apiTurns != 2 || planTurns != 2 || calls != 5 {
		t.Fatalf("unexpected turns: default=%d API=%d plan=%d exchanges=%d", defaults, apiTurns, planTurns, calls)
	}
}
