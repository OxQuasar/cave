package web

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

// Only accept the JWT-shaped Codex access token, not an auth file or refresh token.
var codexJWT = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)
var codexAccount = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func parseCodexToken(token string, now time.Time) (aiCredential, bool) {
	if len(token) > 8192 || !codexJWT.MatchString(token) {
		return aiCredential{}, false
	}
	_, tail, _ := strings.Cut(token, ".")
	payload, _, _ := strings.Cut(tail, ".")
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return aiCredential{}, false
	}
	// These claims only guide expiry and routing; OpenAI authenticates the
	// bearer. Nothing in the token can authenticate a user to Cave.
	var claims struct {
		Exp  int64 `json:"exp"`
		Auth struct {
			Account string `json:"chatgpt_account_id"`
		} `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Exp <= now.Unix() {
		return aiCredential{}, false
	}
	account := claims.Auth.Account
	if account != "" && !codexAccount.MatchString(account) {
		return aiCredential{}, false
	}
	return aiCredential{kind: codexToken, value: token, account: account, expires: time.Unix(claims.Exp, 0).UTC()}, true
}

func (a *app) saveCodexToken(w http.ResponseWriter, r *http.Request, u store.User) {
	if readForm(w, r) && len(r.PostForm["codex_token"]) == 1 {
		if c, ok := parseCodexToken(strings.TrimSpace(r.PostForm.Get("codex_token")), time.Now().UTC()); ok {
			a.saveCredential(w, r, u, c)
			return
		}
	}
	a.problem(w, r, http.StatusBadRequest, u, "Enter an unexpired Codex access token, not your whole auth file or a refresh token.", credentialReturn(r))
}
