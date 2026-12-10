package web

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestAccountPasswordsPostgreSQL(t *testing.T) {
	ctx, st := openWebTestStore(t)
	db := ctx.Value(fixtureDBKey{}).(*sql.DB)
	const origin = "https://cave.example"
	const member = "builder@cave.test"
	const legacy = "legacy@cave.test"
	const shortPassword, minimumPassword, resetPassword = "abc123", "word-72", "moon-39"
	const updatedPassword = "Second long fixture password"
	var mail []string
	h := New(st, Config{AppURL: origin, RequireApproval: true, Mailer: func(_, _, body string) error {
		mail = append(mail, strings.TrimSpace(body))
		return nil
	}})
	request := func(path string, cookie *http.Cookie, form url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		method := http.MethodGet
		if form != nil {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if lang := r.URL.Query().Get("lang"); lang != "" {
			r.Header.Set("Accept-Language", lang)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: HTTP %d, want %d", method, r.URL.Path, w.Code, status)
		}
		return w
	}
	location := func(w *httptest.ResponseRecorder, want string) {
		t.Helper()
		if got := w.Header().Get("Location"); got != want {
			t.Fatalf("redirect to %q, want %q", got, want)
		}
	}
	getCookie := func(w *httptest.ResponseRecorder) *http.Cookie {
		t.Helper()
		for _, c := range w.Result().Cookies() {
			if c.Name == "__Host-cave_session" && c.Value != "" {
				return c
			}
		}
		t.Fatal("no session cookie")
		return nil
	}
	link := func(requestPath, email, linkPath, next string) url.Values {
		t.Helper()
		before := len(mail)
		request(requestPath, nil, url.Values{"email": {email}, "next": {next}}, 200)
		if len(mail) != before+1 {
			t.Fatal("account email not sent")
		}
		_, raw, _ := strings.Cut(mail[before], "\n\n")
		u, err := url.Parse(raw)
		if err != nil || u.Path != linkPath || u.Query().Get("token") == "" || u.Query().Get("next") != next {
			t.Fatal("email link has the wrong route or fields")
		}
		w := request(u.RequestURI(), nil, nil, 200)
		if w.Header().Get("Referrer-Policy") != "strict-origin" || strings.Contains(w.Header().Get("Set-Cookie"), "cave_session") {
			t.Fatal("scanner GET issued a session or did not protect the link")
		}
		return url.Values{"token": {u.Query().Get("token")}, "next": {next}}
	}
	credentials := func(email, password string) url.Values {
		return url.Values{"email": {email}, "password": {password}}
	}

	// No account or password can be obtained by posting a bare email to Login.
	request("/login", nil, credentials(member, ""), 401)
	request(forgotPath, nil, url.Values{"email": {member}}, 200)
	if len(mail) != 0 {
		t.Fatal("unknown address was sent a reset link")
	}
	proof := link(signupPath, member, verifyPath, "")
	wrongPurpose := url.Values{"token": {proof.Get("token")}, "password": {fixturePassword}}
	request(resetPath, nil, wrongPurpose, 400)
	onboarding := request(verifyPath, nil, proof, 303)
	location(onboarding, "/enter")
	cookie := getCookie(onboarding)
	request(verifyPath, nil, proof, 400)
	location(request(personalPath, cookie, nil, 303), "/enter")
	fields := url.Values{"alias": {"Builder"}, "intro": {"Build and share"}}
	request(entryPath, cookie, fields, 400)
	fields.Set("password", shortPassword)
	for _, test := range []struct{ query, hint string }{
		{"?lang=en", "Use at least 7 characters for your password."},
		{"?lang=zh-CN", "请使用至少 7 个字符的密码。"},
	} {
		body := request(entryPath+test.query, cookie, fields, 400).Body.String()
		if !strings.Contains(body, `minlength="7"`) || !strings.Contains(body, test.hint) {
			t.Fatal("incorrect signup password requirement")
		}
	}
	fields.Set("password", minimumPassword)
	location(request(entryPath, cookie, fields, 303), "/enter")
	request("/login", nil, credentials(member, "incorrect password"), 401)
	pendingLogin := request("/login", nil, credentials(member, minimumPassword), 303)
	location(pendingLogin, "/enter")
	if !strings.Contains(request(entryPath, getCookie(pendingLogin), nil, 200).Body.String(), "Your application is pending") {
		t.Fatal("applicant lost access to their status after signing in with a password")
	}

	// Set up an approved pre-password member with an existing session.
	var legacyID string
	if err := db.QueryRowContext(ctx, `INSERT INTO users (email, alias, about_me, approved) VALUES ($1,'Legacy','Existing intro',true) RETURNING id::text`, legacy).Scan(&legacyID); err != nil {
		t.Fatal(err)
	}
	old, oldHash, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO sessions (session_hash, user_id, expires_at) VALUES ($1,$2,now()+interval '1 hour')`, oldHash, legacyID); err != nil {
		t.Fatal(err)
	}
	legacyCookie := &http.Cookie{Name: "__Host-cave_session", Value: old}
	location(request(entryPath, legacyCookie, nil, 303), personalPath)
	request(signupPath, nil, url.Values{"email": {legacy}}, 200)
	if len(mail) != 1 {
		t.Fatal("an existing member received a signup link")
	}
	request("/login", nil, credentials(legacy, fixturePassword), 401)
	reset := link(forgotPath, legacy, resetPath, "forum")
	request(verifyPath, nil, reset, 400)
	reset.Set("password", shortPassword)
	body := request(resetPath, nil, reset, 400).Body.String()
	if !strings.Contains(body, `minlength="7"`) || !strings.Contains(body, "Use at least 7 characters for your password.") {
		t.Fatal("incorrect reset password requirement")
	}
	reset.Set("password", resetPassword)
	w := request(resetPath, nil, reset, 303)
	location(w, "/login?next=forum&password=set")
	if strings.Contains(w.Header().Get("Set-Cookie"), "cave_session") {
		t.Fatal("reset did not require normal password sign-in")
	}
	location(request(entryPath, legacyCookie, nil, 303), "/login")
	request(resetPath, nil, reset, 400)
	first := getCookie(request("/login", nil, credentials(legacy, resetPassword), 303))
	second := getCookie(request("/login", nil, credentials(legacy, resetPassword), 303))
	// Check expiry, then verify a second reset cancels both browser sessions
	// and every other outstanding proof.
	otherProof := []byte("second legacy reset proof")
	if err := st.IssueEmailToken(ctx, legacy, store.EmailReset, otherProof, time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE account_email_tokens SET expires_at=now()-interval '1 second' WHERE token_hash=$1`, otherProof); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ResetPassword(ctx, otherProof, []byte("unused"), time.Now().UTC()); err != store.ErrNotFound {
		t.Fatalf("expired token was not rejected: %v", err)
	}
	// Use a fresh app to skip the email cooldown as a later production retry would.
	h = New(st, Config{AppURL: origin, Mailer: func(_, _, body string) error { mail = append(mail, strings.TrimSpace(body)); return nil }})
	reset = link(forgotPath, legacy, resetPath, "")
	if err := st.IssueEmailToken(ctx, legacy, store.EmailReset, otherProof, time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	reset.Set("password", updatedPassword)
	location(request(resetPath, first, reset, 303), "/login?password=set")
	for _, c := range []*http.Cookie{first, second} {
		location(request(entryPath, c, nil, 303), "/login")
	}
	if _, err := st.ResetPassword(ctx, otherProof, []byte("unused"), time.Now().UTC()); err != store.ErrNotFound {
		t.Fatalf("an outstanding reset survived password reset: %v", err)
	}
	request("/login", nil, credentials(legacy, resetPassword), 401)
	newLogin := request("/login", nil, credentials(legacy, updatedPassword), 303)
	location(newLogin, personalPath)
	u, _, err := st.SessionUser(ctx, tokenHash(getCookie(newLogin).Value), time.Now().UTC())
	if err != nil || u.ID != legacyID || !u.Approved || u.Alias != "Legacy" || u.AboutMe != "Existing intro" {
		t.Fatalf("recovery did not preserve the account: %v", err)
	}
}
