package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestApprovalSurvivesMailFailure(t *testing.T) {
	ctx, st := openWebTestStore(t)
	const rootEmail, applicantEmail = "root@cave.test", "applicant@cave.test"
	if err := st.SetRootAdmins(ctx, []string{rootEmail}); err != nil {
		t.Fatal(err)
	}
	login := func(email string) (string, store.User) {
		t.Helper()
		cookie, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		if err := st.CreateLogin(ctx, email, []byte(email), now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		u, err := st.ConsumeLogin(ctx, []byte(email), hash, nil, now, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return cookie, u
	}
	root, _ := login(rootEmail)
	member, existing := login("existing@cave.test")
	if err := st.SubmitEntry(ctx, existing.ID, "Existing", "Already a member", string(english), store.EntryOptions{}); err != nil {
		t.Fatal(err)
	}
	_, applicant := login(applicantEmail)
	_, other := login("other@cave.test")
	if _, err := st.PersonalPage(ctx, applicant.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("verified applicant should not own a page: %v", err)
	}
	if err := st.SubmitEntry(ctx, applicant.ID, "新成员", "Hello Cave", string(chinese), store.EntryOptions{RequireApproval: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.SubmitEntry(ctx, applicant.ID, "Duplicate", "Not another entry", string(english), store.EntryOptions{RequireApproval: true, ShareEmail: true}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate entry was not blocked: %v", err)
	}
	if err := st.SubmitEntry(ctx, other.ID, "Other", "Second pending request", string(english), store.EntryOptions{RequireApproval: true}); err != nil {
		t.Fatal(err)
	}
	const origin = "https://cave.example"
	attempts := 0
	h := New(st, Config{AppURL: origin, Mailer: func(to, subject, body string) error {
		attempts++
		if to != applicantEmail || subject != "你已获准加入 Cave" || !strings.Contains(body, origin+personalPath) {
			t.Error("approval email should be localized for the applicant and link to My Home")
		}
		return errors.New("fixture SMTP unavailable")
	}})
	post := func(userID, action, location string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, origin+rootPath+"/"+userID, strings.NewReader(url.Values{"action": {action}}.Encode()))
		r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: root})
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != location {
			t.Fatalf("%s: status %d, redirect %q", action, w.Code, w.Header().Get("Location"))
		}
	}
	get := func(path, cookie string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, origin+path, nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-cave_session", Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: HTTP %d", path, w.Code)
		}
		return w.Body.String()
	}
	link := `href="/members/` + applicant.ID + `"`
	if body := get(usersPath, ""); strings.Contains(body, link) || strings.Contains(body, "Hello Cave") || strings.Contains(body, applicantEmail) {
		t.Fatal("Users page exposed a pending applicant")
	}
	if body := get(notificationsPath, member); strings.Contains(body, "awaiting review") || strings.Contains(body, "Notifications (") {
		t.Fatal("a regular member could see pending entry requests")
	}
	if body := get("/personal/settings", root); !strings.Contains(body, "Notifications (2)") {
		t.Fatal("pending entries did not count toward the root admin's badge")
	}
	if body := get(notificationsPath, root); !strings.Contains(body, "Notifications (2)") ||
		!strings.Contains(body, `href="/admin/entry">2 entry requests awaiting review</a>`) || strings.Contains(body, applicantEmail) {
		t.Fatal("Notifications should link to the pending queue without clearing the badge or exposing details")
	}
	post(applicant.ID, "approve", rootPath+"?result=mail-failed")
	if body := get(notificationsPath, root); !strings.Contains(body, "Notifications (1)") || !strings.Contains(body, "1 entry request awaiting review") {
		t.Fatal("approval did not remove the pending request from Notifications")
	}
	post(other.ID, "decline", rootPath+"?result=declined")
	if body := get(notificationsPath, root); strings.Contains(body, "awaiting review") || strings.Contains(body, "Notifications (") {
		t.Fatal("the pending requests should clear after both decisions")
	}
	post(applicant.ID, "retry", rootPath+"?result=mail-unavailable")
	if body := get(usersPath, ""); !strings.Contains(body, link+`>新成员</a><span aria-hidden="true">|</span><span class="index-about">Hello Cave</span>`) || strings.Contains(body, applicantEmail) {
		t.Fatal("Users page should show the approved profile without the sign-in email")
	}
	q, err := st.Entries(ctx)
	if err != nil || len(q.Pending) != 0 || len(q.Unsent) != 1 || q.Unsent[0].UserID != applicant.ID || attempts != 1 {
		t.Fatalf("failed mail should stay in the retry queue without a duplicate send: %+v, %d, %v", q, attempts, err)
	}
	_, u := login(applicantEmail)
	p, err := st.PersonalPage(ctx, u.ID)
	if err != nil || !u.Approved || u.RootAdmin || u.ShareEmail || u.Alias != "新成员" || p.OwnerID != u.ID {
		t.Fatalf("SMTP failure affected admission: approved=%t root=%t alias=%q err=%v", u.Approved, u.RootAdmin, u.Alias, err)
	}
}
