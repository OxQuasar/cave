package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

const (
	loginTTL   = 15 * time.Minute
	sessionTTL = 7 * 24 * time.Hour
	tokenBytes = 32
)

var tokenEncoding = base64.RawURLEncoding.Strict()

func newToken() (string, []byte, error) {
	var secret [tokenBytes]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", nil, err
	}
	hash := sha256.Sum256(secret[:])
	return tokenEncoding.EncodeToString(secret[:]), hash[:], nil
}

func tokenHash(token string) []byte {
	if len(token) != tokenEncoding.EncodedLen(tokenBytes) {
		return nil
	}
	secret, err := tokenEncoding.DecodeString(token)
	if err != nil || len(secret) != tokenBytes {
		return nil
	}
	hash := sha256.Sum256(secret)
	return hash[:]
}

// Bind the account shown on GET to the exact bearer token accepted on POST.
// Altering the encoded address changes the digest and cannot select another
// account. This keeps confirmation read-only and needs no extra store API.
func loginTokenHash(value string) (string, []byte) {
	secret, address, ok := strings.Cut(value, ".")
	if !ok || len(address) > tokenEncoding.EncodedLen(254) || tokenHash(secret) == nil {
		return "", nil
	}
	raw, err := tokenEncoding.DecodeString(address)
	if err != nil || !validEmail(string(raw)) {
		return "", nil
	}
	hash := sha256.Sum256([]byte(value))
	return string(raw), hash[:]
}

type loginConfirmation struct{ Token, Email string }

type sessionInfo struct {
	hash    [sha256.Size]byte
	expires time.Time
}

type sessionContextKey struct{}

func requestSession(r *http.Request) sessionInfo {
	s, _ := r.Context().Value(sessionContextKey{}).(sessionInfo)
	return s
}

func (a *app) sessionHash(r *http.Request) []byte {
	c, err := r.Cookie(a.cookieName)
	if err != nil {
		return nil
	}
	return tokenHash(c.Value)
}

func (a *app) authenticate(r *http.Request) (*http.Request, store.User, error) {
	hash := a.sessionHash(r)
	if hash == nil {
		return r, store.User{}, nil
	}
	u, expires, err := a.store.SessionUser(r.Context(), hash, time.Now().UTC())
	if errors.Is(err, store.ErrNotFound) {
		a.credentials.remove([sha256.Size]byte(hash))
		return r, store.User{}, nil
	}
	if err != nil {
		return r, store.User{}, err
	}
	return r.WithContext(context.WithValue(r.Context(), sessionContextKey{}, sessionInfo{[sha256.Size]byte(hash), expires})), u, nil
}

func (a *app) sessionCookie(token string, now time.Time) *http.Cookie {
	c := &http.Cookie{
		Name: a.cookieName, Value: token, Path: "/", HttpOnly: true,
		Secure: a.secure, SameSite: http.SameSiteLaxMode,
		Expires: now.UTC().Add(sessionTTL), MaxAge: int(sessionTTL.Seconds()),
	}
	if token == "" {
		c.Expires, c.MaxAge = time.Unix(1, 0).UTC(), -1
	}
	return c
}

func validEmail(email string) bool {
	if len(email) > 254 || strings.ContainsAny(email, "\r\n\x00") {
		return false
	}
	parsed, err := mail.ParseAddress(email)
	return err == nil && parsed.Name == "" && parsed.Address == email
}

// Login continuations are named application destinations. Incoming URLs never
// become redirect targets, and the selected action still requires its usual
// authorization (and a separate POST for mutations).
var loginDestinations = map[string]string{
	"":         personalPath,
	"chat":     personalPath + "?view=draft#chat-heading",
	"links":    personalLinksPath + "#homepage-links",
	"settings": aiSettings,
	"agent":    aiSettings + "#local-agent-heading",
	"post":     "/shared/hacker-house/projects#post-project",
	"forum":    forumPath,
}

func loginDestination(next string) string {
	if path := loginDestinations[next]; path != "" {
		return path
	}
	return communityLoginDestination(next)
}

func loginNext(r *http.Request) string {
	values := r.PostForm
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		values = r.URL.Query()
	}
	if selected := values["next"]; len(selected) == 1 {
		if loginDestination(selected[0]) != "" {
			return selected[0]
		}
	}
	return ""
}

func loginPath(next string) string { return withLoginNext("/login", next) }

func withLoginNext(path, next string) string {
	if next == "" {
		return path
	}
	return path + "?next=" + url.QueryEscape(next)
}

func (a *app) login(w http.ResponseWriter, r *http.Request, u store.User) {
	a.render(w, r, http.StatusOK, "login", view{Title: "Sign in", Next: loginNext(r), User: u})
}

func (a *app) sendLogin(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid sign-in form.", "/login")
		return
	}
	next := loginNext(r)
	back := loginPath(next)
	email := strings.ToLower(strings.TrimSpace(r.PostForm.Get("email")))
	if !validEmail(email) {
		a.problem(w, r, http.StatusBadRequest, u, "Enter a valid email address.", back)
		return
	}
	if a.config.Mailer == nil {
		a.problem(w, r, http.StatusServiceUnavailable, u, "Email sign-in is unavailable.", back)
		return
	}
	if a.secure {
		member, err := a.store.MemberLogin(r.Context(), email)
		if err != nil {
			a.fail(w, r, u, err, back)
			return
		}
		limit, cap := &a.entryLoginLimit, entryLoginDailyLimit
		if member {
			limit, cap = &a.loginLimit, loginDailyLimit
		}
		if wait := limit.reserve(email, time.Now(), cap); wait > 0 {
			w.Header().Set("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
			a.problem(w, r, http.StatusTooManyRequests, u, "Too many sign-in requests. Try again later.", back)
			return
		}
	}
	secret, _, err := newToken()
	token := secret + "." + tokenEncoding.EncodeToString([]byte(email))
	if err == nil {
		_, hash := loginTokenHash(token)
		err = a.store.CreateLogin(r.Context(), email, hash, time.Now().UTC().Add(loginTTL))
	}
	if errors.Is(err, store.ErrSuspended) {
		// Do not disclose an account's status based only on a submitted email.
		a.loginSent(w, r, u)
		return
	}
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	lang := requestLanguage(r)
	query := url.Values{"token": {token}, "lang": {string(lang)}}
	if next != "" {
		query.Set("next", next)
	}
	link := a.origin + "/login/confirm?" + query.Encode()
	subject := lang.T("Sign in to Cave", "登录 Cave")
	instructions := lang.T("Open this link to confirm sign-in. It expires in 15 minutes and can be used once.", "请打开下方链接并确认登录。链接仅可使用一次，15 分钟内有效。")
	if err := a.config.Mailer(email, subject, instructions+"\n\n"+link+"\n"); err != nil {
		// Mailer errors may include the message or link; do not log them.
		a.config.Log.Warn("Cave sign-in email could not be sent")
		a.problem(w, r, http.StatusServiceUnavailable, u, "Cave could not send the sign-in email. Try again later.", back)
		return
	}
	a.loginSent(w, r, u)
}

func (a *app) loginSent(w http.ResponseWriter, r *http.Request, u store.User) {
	a.render(w, r, http.StatusOK, "loginSent", view{Title: "Check your inbox", Next: loginNext(r), User: u})
}

func (a *app) confirmLogin(w http.ResponseWriter, r *http.Request, u store.User) {
	token := r.URL.Query().Get("token")
	email, hash := loginTokenHash(token)
	if hash == nil {
		a.invalidLogin(w, r, u)
		return
	}
	// This GET does not consume the token (or create any session). Email link
	// scanners may visit it before the recipient opens it. Strip the token from
	// subsequent Referers without making the form POST's Origin opaque.
	w.Header().Set("Referrer-Policy", "strict-origin")
	a.render(w, r, http.StatusOK, "confirmLogin", view{Title: "Confirm sign-in", Next: loginNext(r), User: u, Data: loginConfirmation{Token: token, Email: email}})
}

func (a *app) consumeLogin(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) {
		a.invalidLogin(w, r, u)
		return
	}
	_, hash := loginTokenHash(r.PostForm.Get("token"))
	if hash == nil {
		a.invalidLogin(w, r, u)
		return
	}
	token, sessionHash, err := newToken()
	now := time.Now().UTC()
	var signedIn store.User
	if err == nil {
		signedIn, err = a.replaceSession(r.Context(), requestSession(r), hash, sessionHash, now)
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrSuspended) {
		a.invalidLogin(w, r, u)
		return
	}
	if err != nil {
		a.fail(w, r, u, err, "/login")
		return
	}
	http.SetCookie(w, a.sessionCookie(token, now))
	if !signedIn.Approved {
		http.Redirect(w, r, withLoginNext(entryPath, entryNext(r)), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, loginDestination(loginNext(r)), http.StatusSeeOther)
}

func (a *app) invalidLogin(w http.ResponseWriter, r *http.Request, u store.User) {
	a.problem(w, r, http.StatusBadRequest, u, "This sign-in link is invalid, expired, or already used. Request a new link.", loginPath(loginNext(r)))
}

func (a *app) replaceSession(ctx context.Context, old sessionInfo, loginHash, newHash []byte, now time.Time) (store.User, error) {
	var previous []byte
	if !old.expires.IsZero() {
		previous = old.hash[:]
	}
	var user store.User
	err := a.revokeSessionKey(old, func() error {
		var err error
		user, err = a.store.ConsumeLogin(ctx, loginHash, newHash, previous, now, now.Add(sessionTTL))
		return err
	})
	return user, err
}

func (a *app) revokeSessionKey(s sessionInfo, revoke func() error) error {
	a.keyChanges.Lock()
	defer a.keyChanges.Unlock()
	if err := revoke(); err != nil {
		return err
	}
	a.credentials.remove(s.hash)
	return nil
}

// Check the initiating browser session under the same lock used for local
// revocation. Parse request bodies before taking it.
func (a *app) withActiveSession(ctx context.Context, s sessionInfo, userID string, run func() error) error {
	a.keyChanges.Lock()
	defer a.keyChanges.Unlock()
	u, _, err := a.store.SessionUser(ctx, s.hash[:], time.Now().UTC())
	if err != nil {
		return err
	}
	if !u.Approved || u.ID != userID {
		return store.ErrForbidden
	}
	return run()
}

func (a *app) logout(w http.ResponseWriter, r *http.Request, u store.User) {
	session := requestSession(r)
	if err := a.revokeSessionKey(session, func() error {
		return a.store.DeleteSession(r.Context(), session.hash[:])
	}); err != nil {
		a.fail(w, r, u, err, "/")
		return
	}
	http.SetCookie(w, a.sessionCookie("", time.Now().UTC()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
