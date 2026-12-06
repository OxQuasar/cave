package web

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/OxQuasar/cave/internal/siwc"
	"github.com/OxQuasar/cave/internal/store"
)

const (
	chatGPTPath       = personalPath + "/chatgpt/"
	chatGPTStart      = chatGPTPath + "start"
	chatGPTCallback   = chatGPTPath + "callback"
	chatGPTFinish     = chatGPTPath + "finish"
	chatGPTDisconnect = chatGPTPath + "disconnect"
	aiSettings        = personalPath + "#ai-settings"
	chatGPTAttemptTTL = 5 * time.Minute
	maxChatGPTPending = 128
)

type chatGPTClient interface {
	Authorize(redirect, hostID string, a siwc.Attempt) string
	Exchange(ctx context.Context, redirect, clientID, code string, a siwc.Attempt) (siwc.Grant, error)
}

type chatGPTAttempt struct {
	attempt        siwc.Attempt
	session        [sha256.Size]byte
	expires        time.Time
	timer          *time.Timer
	code, clientID string
	consumed       bool // Exchanging; keep only the session binding until the result can be installed.
}

// ChatGPTCallbackURL uses the app's browser-facing port, not the container port.
func ChatGPTCallbackURL(appURL string) (*url.URL, error) {
	u, err := parseOrigin(appURL)
	if err != nil || u.Scheme != "http" || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1") {
		return nil, errors.New("ChatGPT connections require a local HTTP CAVE_APP_URL")
	}
	host := "127.0.0.1"
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	return &url.URL{Scheme: "http", Host: host, Path: chatGPTCallback}, nil
}

// chatGPTRoute is dispatched before ServeMux so it never cleans or redirects
// these paths with the original query (which can contain an authorization code).
func (a *app) chatGPTRoute(w http.ResponseWriter, r *http.Request) {
	if a.chatGPTCallback == nil || r.URL.EscapedPath() != r.URL.Path {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	method, host := http.MethodGet, a.appHost
	switch r.URL.Path {
	case chatGPTStart, chatGPTDisconnect:
		method = http.MethodPost
	case chatGPTCallback:
		host = a.chatGPTCallback.Host
	case chatGPTFinish:
	default:
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if r.Host != host {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == chatGPTCallback {
		a.receiveChatGPT(w, r) // The localhost session cookie need not be present here.
		return
	}
	r, u, err := a.authenticate(r)
	if err != nil {
		chatGPTFailure(w, http.StatusServiceUnavailable)
		return
	}
	if u.ID == "" {
		chatGPTFailure(w, http.StatusUnauthorized)
		return
	}
	switch r.URL.Path {
	case chatGPTStart:
		a.startChatGPT(w, r, u)
	case chatGPTFinish:
		a.finishChatGPT(w, r)
	case chatGPTDisconnect:
		a.disconnectChatGPT(w, r)
	}
}

func (a *app) startChatGPT(w http.ResponseWriter, r *http.Request, u store.User) {
	s := requestSession(r)
	attempt := siwc.NewAttempt()
	target := a.config.chatGPTClient.Authorize(a.chatGPTCallback.String(), a.config.ChatGPTHostID, attempt)
	if target == "" || !a.beginChatGPT(r.Context(), s, attempt) {
		chatGPTFailure(w, http.StatusServiceUnavailable)
		return
	}
	// Start a fresh navigation from a document so form-action 'self' stays
	// intact. Browsers may block a cross-origin HTTP redirect from the POST.
	a.render(w, http.StatusOK, "chatGPTAuthorize", view{Title: "Connect ChatGPT", User: u, Data: target})
}

func (a *app) beginChatGPT(ctx context.Context, s sessionInfo, attempt siwc.Attempt) bool {
	a.keyChanges.Lock()
	defer a.keyChanges.Unlock()
	now := time.Now().UTC()
	_, expires, err := a.store.SessionUser(ctx, s.hash[:], now)
	if err != nil {
		return false
	}
	a.cancelChatGPT(s.hash)
	if len(a.chatGPTAttempts) >= maxChatGPTPending {
		return false
	}
	p := &chatGPTAttempt{attempt: attempt, session: s.hash, expires: minTime(expires, now.Add(chatGPTAttemptTTL))}
	if !time.Now().UTC().Before(p.expires) {
		return false
	}
	if a.chatGPTAttempts == nil {
		a.chatGPTAttempts = make(map[string]*chatGPTAttempt)
	}
	state := attempt.State
	p.timer = time.AfterFunc(time.Until(p.expires), func() {
		a.keyChanges.Lock()
		defer a.keyChanges.Unlock()
		if a.chatGPTAttempts[state] == p {
			a.dropChatGPT(state, p)
		}
	})
	a.chatGPTAttempts[state] = p
	return true
}

// These helpers require keyChanges. Removing the pending entry also prevents
// any already-started exchange from installing its result later.
func (a *app) cancelChatGPT(session [sha256.Size]byte) {
	for state, p := range a.chatGPTAttempts {
		if p.session == session {
			a.dropChatGPT(state, p)
		}
	}
}

func (a *app) dropChatGPT(state string, p *chatGPTAttempt) {
	p.timer.Stop()
	p.attempt, p.code, p.clientID = siwc.Attempt{}, "", ""
	delete(a.chatGPTAttempts, state)
}

func chatGPTQuery(r *http.Request) (string, url.Values) {
	if len(r.URL.RawQuery) > 16<<10 {
		return "", nil
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["state"]) != 1 || tokenHash(q.Get("state")) == nil {
		return "", nil
	}
	return q.Get("state"), q
}

func (a *app) receiveChatGPT(w http.ResponseWriter, r *http.Request) {
	state, q := chatGPTQuery(r)
	if !a.stageChatGPT(state, q) {
		chatGPTFailure(w, http.StatusBadRequest)
		return
	}
	chatGPTRedirect(w, a.origin+chatGPTFinish+"?"+url.Values{"state": {state}}.Encode())
}

func (a *app) stageChatGPT(state string, q url.Values) bool {
	a.keyChanges.Lock()
	defer a.keyChanges.Unlock()
	p := a.chatGPTAttempts[state]
	if p == nil || p.consumed || p.code != "" || !time.Now().UTC().Before(p.expires) {
		return false
	}
	code, clientID := q.Get("code"), q.Get("client_id")
	if q.Has("error") || len(q["code"]) != 1 || code == "" || len(code) > 4096 ||
		len(q["client_id"]) != 1 || clientID == "" || len(clientID) > 256 {
		a.dropChatGPT(state, p)
		return false
	}
	p.code, p.clientID = code, clientID
	return true
}

func (a *app) finishChatGPT(w http.ResponseWriter, r *http.Request) {
	state, q := chatGPTQuery(r)
	s := requestSession(r)
	if len(q) != 1 {
		chatGPTFailure(w, http.StatusBadRequest)
		return
	}
	p, attempt, code, clientID := a.takeChatGPT(state, s)
	if p == nil {
		chatGPTFailure(w, http.StatusBadRequest)
		return
	}
	// No network I/O under keyChanges. Sign-out, a replacement choice, or
	// disconnect can invalidate the in-flight attempt before it is installed.
	ctx, cancel := context.WithDeadline(r.Context(), p.expires)
	defer cancel()
	grant, err := a.config.chatGPTClient.Exchange(ctx, a.chatGPTCallback.String(), clientID, code, attempt)
	if !a.installChatGPT(ctx, state, p, s, grant, err) {
		chatGPTFailure(w, http.StatusBadRequest)
		return
	}
	chatGPTRedirect(w, personalPath+"?chatgpt=connected#ai-settings")
}

func (a *app) takeChatGPT(state string, s sessionInfo) (*chatGPTAttempt, siwc.Attempt, string, string) {
	a.keyChanges.Lock()
	defer a.keyChanges.Unlock()
	p := a.chatGPTAttempts[state]
	now := time.Now().UTC()
	if p == nil || p.session != s.hash || !now.Before(s.expires) || !now.Before(p.expires) || p.code == "" || p.consumed {
		return nil, siwc.Attempt{}, "", ""
	}
	attempt, code, clientID := p.attempt, p.code, p.clientID
	p.attempt, p.code, p.clientID, p.consumed = siwc.Attempt{}, "", "", true
	return p, attempt, code, clientID
}

func (a *app) installChatGPT(ctx context.Context, state string, p *chatGPTAttempt, s sessionInfo, grant siwc.Grant, exchangeErr error) bool {
	a.keyChanges.Lock()
	defer a.keyChanges.Unlock()
	if a.chatGPTAttempts[state] != p {
		return false
	}
	a.dropChatGPT(state, p)
	now := time.Now().UTC()
	if exchangeErr != nil || ctx.Err() != nil || !now.Before(p.expires) || grant.Token == "" || grant.Model == "" || !now.Before(grant.Expires) {
		return false
	}
	_, expires, err := a.store.SessionUser(ctx, s.hash[:], now)
	if err != nil || ctx.Err() != nil || !time.Now().UTC().Before(p.expires) {
		return false
	}
	s.expires = expires
	return a.openAIKeys.save(s, openAICredential{value: grant.Token, model: grant.Model, expires: grant.Expires})
}

func (a *app) disconnectChatGPT(w http.ResponseWriter, r *http.Request) {
	s := requestSession(r)
	a.keyChanges.Lock()
	a.cancelChatGPT(s.hash)
	a.openAIKeys.removeKind(s.hash, true)
	a.keyChanges.Unlock()
	chatGPTRedirect(w, aiSettings)
}

func chatGPTFailure(w http.ResponseWriter, status int) {
	http.Error(w, "Cave could not connect to ChatGPT. Return to AI settings on your homepage to try again.", status)
}

func chatGPTRedirect(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusSeeOther)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
