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
	"post":     "/shared/hacker-house",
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
	var message string
	if r.URL.Query().Get("password") == "set" {
		message = "Password saved. Sign in with your new password."
	}
	a.render(w, r, http.StatusOK, "login", view{Title: "Sign in", Next: loginNext(r), User: u, Message: message})
}

func (a *app) signIn(w http.ResponseWriter, r *http.Request, u store.User) {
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
	invalid := func() {
		a.render(w, r, http.StatusUnauthorized, "login", view{Title: "Sign in", User: u, Next: next, Back: back,
			Message: "Email or password is incorrect.", Data: email})
	}
	password := r.PostForm.Get("password")
	if password == "" || len(password) > passwordMaxBytes {
		invalid()
		return
	}
	if !a.startPasswordWork(w, r, u, back) {
		return
	}
	if !a.passwordLimit.allow(email, time.Now().UTC()) {
		<-passwordWork
		a.problem(w, r, http.StatusTooManyRequests, u, "Too many sign-in requests. Try again later.", back)
		return
	}
	hash, err := a.store.PasswordHash(r.Context(), email)
	if err != nil {
		<-passwordWork
		a.fail(w, r, u, err, back)
		return
	}
	valid := checkPassword(password, hash)
	<-passwordWork
	if !valid {
		invalid()
		return
	}
	now := time.Now().UTC()
	token, err := a.replaceSession(r, now, func(hashNext, previous []byte) (store.User, error) {
		return a.store.SignInPassword(r.Context(), email, hash, hashNext, previous, now.Add(sessionTTL))
	})
	if errors.Is(err, store.ErrNotFound) {
		invalid()
		return
	}
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	a.passwordLimit.clear(email)
	http.SetCookie(w, a.sessionCookie(token.value, now))
	if !token.user.Approved {
		http.Redirect(w, r, withLoginNext(entryPath, entryNext(r)), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, loginDestination(next), http.StatusSeeOther)
}

func (a *app) startPasswordWork(w http.ResponseWriter, r *http.Request, u store.User, back string) bool {
	select {
	case passwordWork <- struct{}{}:
		return true
	default:
		w.Header().Set("Retry-After", "1")
		a.problem(w, r, http.StatusServiceUnavailable, u, "Sign-in is busy. Try again shortly.", back)
		return false
	}
}

type signedSession struct {
	value string
	user  store.User
}

func (a *app) replaceSession(r *http.Request, now time.Time, save func(hash, previous []byte) (store.User, error)) (signedSession, error) {
	value, hash, err := newToken()
	if err != nil {
		return signedSession{}, err
	}
	old := requestSession(r)
	var previous []byte
	if old.expires.After(now) {
		previous = old.hash[:]
	}
	result := signedSession{value: value}
	err = a.revokeSessionKey(old, func() error {
		var err error
		result.user, err = save(hash, previous)
		return err
	})
	return result, err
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
