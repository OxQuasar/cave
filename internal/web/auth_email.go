package web

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

const (
	signupPath = "/signup"
	forgotPath = "/forgot-password"
	verifyPath = "/login/confirm"
	resetPath  = "/forgot-password/reset"
)

func (a *app) registerAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", a.route(false, a.login))
	mux.HandleFunc("POST /login", a.route(false, a.signIn))
	mux.HandleFunc("POST /logout", a.sessionRoute(a.logout))
	for _, flow := range []emailLinkFlow{
		{store.EmailSignup, signupPath, verifyPath, "Create an account"},
		{store.EmailReset, forgotPath, resetPath, "Forgot password"},
	} {
		mux.HandleFunc("GET "+flow.path, a.route(false, func(w http.ResponseWriter, r *http.Request, u store.User) {
			a.render(w, r, http.StatusOK, "emailRequest", view{Title: flow.title, Next: loginNext(r), User: u, Data: flow})
		}))
		mux.HandleFunc("GET "+flow.path+"/sent", a.route(false, func(w http.ResponseWriter, r *http.Request, u store.User) {
			a.emailSent(w, r, u, flow)
		}))
		mux.HandleFunc("POST "+flow.path, a.route(false, func(w http.ResponseWriter, r *http.Request, u store.User) {
			a.sendEmailLink(w, r, u, flow)
		}))
		mux.HandleFunc("GET "+flow.linkPath, a.route(false, func(w http.ResponseWriter, r *http.Request, u store.User) {
			a.confirmEmailLink(w, r, u, flow)
		}))
	}
	mux.HandleFunc("POST "+verifyPath, a.route(false, a.verifySignup))
	mux.HandleFunc("POST "+resetPath, a.route(false, a.resetPassword))
}

type emailLinkFlow struct {
	purpose               store.EmailFlow
	path, linkPath, title string
}

func (flow emailLinkFlow) Path() string { return flow.path }
func (flow emailLinkFlow) Reset() bool  { return flow.purpose == store.EmailReset }

func (a *app) sendEmailLink(w http.ResponseWriter, r *http.Request, u store.User, flow emailLinkFlow) {
	validForm := readForm(w, r)
	next := loginNext(r)
	back := withLoginNext(flow.path, next)
	if a.secure {
		limit := &a.signupIPLimit
		if flow.Reset() {
			limit = &a.resetIPLimit
		}
		if wait := limit.allow(emailClientIP(r, a.config.TrustProxyClientIP), time.Now()); wait > 0 {
			w.Header().Set("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
			a.problem(w, r, http.StatusTooManyRequests, u, "Too many email requests. Try again later.", back)
			return
		}
	}
	if !validForm {
		a.problem(w, r, http.StatusBadRequest, u, "Invalid sign-in form.", back)
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.PostForm.Get("email")))
	if !validEmail(email) {
		a.problem(w, r, http.StatusBadRequest, u, "Enter a valid email address.", back)
		return
	}
	if a.config.Mailer == nil {
		a.problem(w, r, http.StatusServiceUnavailable, u, "Account email is unavailable.", back)
		return
	}
	eligible, member, err := a.store.EmailFlowStatus(r.Context(), email, flow.purpose)
	if err != nil {
		a.fail(w, r, u, err, back)
		return
	}
	if !eligible {
		a.emailSent(w, r, u, flow)
		return
	}
	if a.secure {
		reserved := a.emailLimit.reserve(email, time.Now(), member)
		if reserved == 0 {
			// Do not expose the account-specific cooldown or budget as an oracle.
			a.emailSent(w, r, u, flow)
			return
		}
		if reserved == accountEmailDailyLimit-10 || reserved == accountEmailDailyLimit {
			pool := "new_or_pending"
			if member {
				pool = "existing_or_root"
			}
			a.config.Log.Warn("Cave account email budget", "pool", pool, "reserved", reserved, "limit", accountEmailDailyLimit)
		}
	}
	secret, _, err := newToken()
	token := secret + "." + tokenEncoding.EncodeToString([]byte(email))
	if err == nil {
		_, hash := loginTokenHash(token)
		err = a.store.IssueEmailToken(r.Context(), email, flow.purpose, hash, time.Now().UTC().Add(loginTTL))
	}
	if errors.Is(err, store.ErrNotFound) {
		a.emailSent(w, r, u, flow)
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
	link := a.origin + flow.linkPath + "?" + query.Encode()
	subject := lang.T("Verify your Cave email", "验证 Cave 邮箱")
	instructions := lang.T("Open this link to verify your email and apply to join Cave.", "打开下方链接验证邮箱并申请加入 Cave。")
	if flow.Reset() {
		subject = lang.T("Reset your Cave password", "重置 Cave 密码")
		instructions = lang.T("Open this link to set a new Cave password.", "打开下方链接设置新的 Cave 密码。")
	}
	instructions += " " + lang.T("The link expires in 15 minutes and can be used once.", "链接仅可使用一次，15 分钟内有效。")
	if err := a.config.Mailer(email, subject, instructions+"\n\n"+link+"\n"); err != nil {
		// Mailer errors may include the message or link. Keep the response generic.
		a.config.Log.Warn("Cave account email could not be sent", "flow", flow.purpose)
	}
	a.emailSent(w, r, u, flow)
}

func (a *app) emailSent(w http.ResponseWriter, r *http.Request, u store.User, flow emailLinkFlow) {
	next := loginNext(r)
	a.render(w, r, http.StatusOK, "loginSent", view{Title: "Check your inbox", Next: next, User: u,
		Back: withLoginNext(flow.path+"/sent", next), Data: flow})
}

func (a *app) confirmEmailLink(w http.ResponseWriter, r *http.Request, u store.User, flow emailLinkFlow) {
	token := r.URL.Query().Get("token")
	email, hash := loginTokenHash(token)
	if hash == nil {
		a.invalidEmailLink(w, r, u, flow.path)
		return
	}
	// GET is read-only (including for email scanners), and must not leak the
	// token in Referer headers. Keep Origin available on the form POST.
	w.Header().Set("Referrer-Policy", "strict-origin")
	screen, title := "confirmLogin", "Verify email"
	if flow.Reset() {
		screen, title = "resetPassword", "Set a new password"
	}
	a.render(w, r, http.StatusOK, screen, view{Title: title, Next: loginNext(r), User: u, Data: loginConfirmation{Token: token, Email: email}})
}

func (a *app) verifySignup(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) {
		a.invalidEmailLink(w, r, u, signupPath)
		return
	}
	_, hash := loginTokenHash(r.PostForm.Get("token"))
	if hash == nil {
		a.invalidEmailLink(w, r, u, signupPath)
		return
	}
	now := time.Now().UTC()
	token, err := a.replaceSession(r, now, func(hashNext, previous []byte) (store.User, error) {
		return a.store.VerifySignup(r.Context(), hash, hashNext, previous, now, now.Add(sessionTTL))
	})
	if errors.Is(err, store.ErrNotFound) {
		a.invalidEmailLink(w, r, u, signupPath)
		return
	}
	if err != nil {
		a.fail(w, r, u, err, signupPath)
		return
	}
	http.SetCookie(w, a.sessionCookie(token.value, now))
	http.Redirect(w, r, withLoginNext(entryPath, entryNext(r)), http.StatusSeeOther)
}

func (a *app) resetPassword(w http.ResponseWriter, r *http.Request, u store.User) {
	if !readForm(w, r) {
		a.invalidEmailLink(w, r, u, forgotPath)
		return
	}
	token := r.PostForm.Get("token")
	email, hash := loginTokenHash(token)
	if hash == nil {
		a.invalidEmailLink(w, r, u, forgotPath)
		return
	}
	next := loginNext(r)
	query := url.Values{"token": {token}}
	if next != "" {
		query.Set("next", next)
	}
	back := resetPath + "?" + query.Encode()
	w.Header().Set("Referrer-Policy", "strict-origin")
	password := r.PostForm.Get("password")
	if !validNewPassword(password) {
		a.render(w, r, http.StatusBadRequest, "resetPassword", view{Title: "Set a new password", User: u, Back: back, Next: next,
			Message: passwordRule(requestLanguage(r)), Data: loginConfirmation{Token: token, Email: email}})
		return
	}
	if err := a.store.CheckEmailToken(r.Context(), store.EmailReset, hash, time.Now().UTC()); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			a.invalidEmailLink(w, r, u, forgotPath)
		} else {
			a.fail(w, r, u, err, forgotPath)
		}
		return
	}
	if !a.startPasswordWork(w, r, u, back) {
		return
	}
	passwordHash := hashPassword(password)
	<-passwordWork
	now := time.Now().UTC()
	var revokedHere bool
	err := func() error {
		a.keyChanges.Lock()
		defer a.keyChanges.Unlock()
		revoked, err := a.store.ResetPassword(r.Context(), hash, passwordHash, now)
		if err != nil {
			return err
		}
		for _, raw := range revoked {
			if len(raw) == sha256.Size {
				revokedHash := [sha256.Size]byte(raw)
				a.credentials.remove(revokedHash)
				revokedHere = revokedHere || requestSession(r).hash == revokedHash
			}
		}
		return nil
	}()
	if errors.Is(err, store.ErrNotFound) {
		a.invalidEmailLink(w, r, u, forgotPath)
		return
	}
	if err != nil {
		a.fail(w, r, u, err, forgotPath)
		return
	}
	a.passwordLimit.clear(email)
	if revokedHere {
		http.SetCookie(w, a.sessionCookie("", now))
	}
	query = url.Values{"password": {"set"}}
	if next != "" {
		query.Set("next", next)
	}
	http.Redirect(w, r, "/login?"+query.Encode(), http.StatusSeeOther)
}

func (a *app) invalidEmailLink(w http.ResponseWriter, r *http.Request, u store.User, path string) {
	a.problem(w, r, http.StatusBadRequest, u, "This email link is invalid, expired, or already used. Request a new link.", withLoginNext(path, loginNext(r)))
}
