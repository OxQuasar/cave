package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestLoginLimit(t *testing.T) {
	for _, tc := range []struct {
		name string
		cap  int
	}{{"new or pending", entryLoginDailyLimit}, {"member or root", loginDailyLimit}} {
		t.Run(tc.name, func(t *testing.T) {
			var limit loginLimiter
			now := time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)
			if wait := limit.reserve("first@example.test", now, tc.cap); wait != 0 {
				t.Fatalf("first request delayed by %v", wait)
			}
			if wait := limit.reserve("first@example.test", now.Add(time.Second), tc.cap); wait != 59*time.Second {
				t.Fatalf("repeat request delay = %v", wait)
			}
			for n := 1; n < tc.cap; n++ {
				if wait := limit.reserve(fmt.Sprintf("test-%d@example.test", n), now, tc.cap); wait != 0 {
					t.Fatalf("request %d delayed by %v", n+1, wait)
				}
			}
			if wait := limit.reserve("last@example.test", now, tc.cap); wait != 12*time.Hour {
				t.Fatalf("global quota delay = %v", wait)
			}
			if wait := limit.reserve("last@example.test", now.Add(12*time.Hour), tc.cap); wait != 0 {
				t.Fatalf("request after midnight UTC delayed by %v", wait)
			}
		})
	}
}

func TestLimitedLoginKeepsLanguageAndDestination(t *testing.T) {
	const origin = "https://sudocave.example"
	const email = "first@example.test"
	_, st := openWebTestStore(t)
	a := &app{store: st, config: Config{Mailer: func(_, _, _ string) error {
		t.Fatal("rate-limited request tried to send mail")
		return nil
	}}, origin: origin, secure: true}
	if wait := a.entryLoginLimit.reserve(email, time.Now(), entryLoginDailyLimit); wait != 0 {
		t.Fatalf("first request delayed by %v", wait)
	}
	r := httptest.NewRequest(http.MethodPost, origin+"/login", strings.NewReader("email=first%40example.test&next=post"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Accept-Language", "zh-CN")
	w := httptest.NewRecorder()
	a.sendLogin(w, r, store.User{})
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" ||
		w.Header().Get("Content-Language") != "zh-CN" || !strings.Contains(w.Body.String(), `href="/login?next=post"`) ||
		!strings.Contains(w.Body.String(), "登录请求过多，请稍后重试。") {
		t.Fatalf("rate-limited login lost retry, language, or destination: %d, %v", w.Code, w.Header())
	}
}
