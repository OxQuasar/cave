package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/OxQuasar/cave/internal/store"
)

func TestLoginLimit(t *testing.T) {
	now := time.Date(2026, time.December, 11, 23, 40, 0, 0, time.UTC)
	var limit loginLimiter
	for _, member := range []bool{false, true} {
		for n := 1; n <= 50; n++ {
			if got := limit.reserve(fmt.Sprintf("%t-%d@example.test", member, n), now, member); got != n {
				t.Fatalf("member=%t send %d: got %d", member, n, got)
			}
		}
		if got := limit.reserve("overflow@example.test", now, member); got != 0 {
			t.Fatalf("member=%t exceeded daily quota: %d", member, got)
		}
	}
	midnight := now.Add(20 * time.Minute)
	for _, member := range []bool{false, true} {
		if got := limit.reserve(fmt.Sprintf("next-%t@example.test", member), midnight, member); got != 1 {
			t.Fatalf("member=%t quota did not reset at midnight UTC: %d", member, got)
		}
	}
}

func TestEmailAddressLimit(t *testing.T) {
	const email = "first@example.test"
	now := time.Date(2026, time.December, 11, 23, 58, 0, 0, time.UTC)
	var limit loginLimiter
	if limit.reserve(email, now, false) == 0 || limit.reserve(email, now.Add(time.Second), false) != 0 {
		t.Fatal("expected one send per minute")
	}
	if limit.reserve(email, now.Add(time.Minute), false) == 0 || limit.reserve(email, now.Add(2*time.Minute), true) == 0 {
		t.Fatal("second or third send was denied")
	}
	if limit.reserve(email, now.Add(59*time.Minute), true) != 0 || limit.reserve(email, now.Add(time.Hour), true) == 0 {
		t.Fatal("expected a rolling three sends per hour even across midnight and across pools")
	}
}

func TestEmailIPWindow(t *testing.T) {
	var limit emailIPLimiter
	now := time.Now().UTC()
	ip := netip.MustParseAddr("192.0.2.1")
	for n := range 5 {
		if wait := limit.allow(ip, now.Add(time.Duration(n)*time.Minute)); wait != 0 {
			t.Fatalf("premature limit: %v", wait)
		}
	}
	if wait := limit.allow(ip, now.Add(5*time.Minute)); wait != 10*time.Minute {
		t.Fatalf("incorrect Retry-After duration: %v", wait)
	}
	if wait := limit.allow(ip, now.Add(15*time.Minute)); wait != 0 {
		t.Fatalf("first request in window should have expired: %v", wait)
	}
}

func TestEmailIPLimitHTTP(t *testing.T) {
	const origin = "https://sudocave.example"
	a := &app{origin: origin, secure: true, config: Config{TrustProxyClientIP: true}}
	signup := emailLinkFlow{store.EmailSignup, signupPath, verifyPath, "Create an account"}
	reset := emailLinkFlow{store.EmailReset, forgotPath, resetPath, "Forgot password"}
	post := func(flow emailLinkFlow, forwarded string) *httptest.ResponseRecorder {
		// An invalid email can't send mail. It still counts toward the IP limit.
		r := httptest.NewRequest(http.MethodPost, origin+flow.path, strings.NewReader("email=invalid&next=forum"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Accept-Language", "zh-CN")
		r.Header.Set("X-Forwarded-For", forwarded)
		w := httptest.NewRecorder()
		a.sendEmailLink(w, r, store.User{}, flow)
		return w
	}
	for n := range 5 {
		w := post(signup, fmt.Sprintf("198.51.100.%d, 192.0.2.1", n+1))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("request %d: %d", n+1, w.Code)
		}
	}
	blocked := post(signup, "198.51.100.7, ::ffff:192.0.2.1")
	if blocked.Code != http.StatusTooManyRequests || blocked.Header().Get("Retry-After") == "" ||
		!strings.Contains(blocked.Body.String(), "邮件请求过多") || !strings.Contains(blocked.Body.String(), `href="/signup?next=forum"`) {
		t.Fatalf("unexpected throttle response: %d, %v", blocked.Code, blocked.Header())
	}
	if post(signup, "192.0.2.2").Code != http.StatusBadRequest || post(reset, "192.0.2.1").Code != http.StatusBadRequest {
		t.Fatal("signup limit also blocked an unrelated IP or the reset route")
	}
	r := httptest.NewRequest(http.MethodPost, origin+signup.path, nil)
	r.RemoteAddr = "192.0.2.4:1234"
	r.Header.Set("X-Forwarded-For", "192.0.2.5")
	if got := emailClientIP(r, false).String(); got != "192.0.2.4" {
		t.Fatalf("untrusted forwarding overrode the direct peer: %s", got)
	}
}

func TestPasswordLimitIsPerAddress(t *testing.T) {
	var limit passwordLimiter
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	for range 8 {
		if !limit.allow("first@example.test", now) {
			t.Fatal("premature limit")
		}
	}
	if limit.allow("first@example.test", now) || !limit.allow("second@example.test", now) {
		t.Fatal("incorrect limit or unrelated address blocked")
	}
	if !limit.allow("first@example.test", now.Add(10*time.Minute)) {
		t.Fatal("limit did not expire")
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
	if reserved := a.emailLimit.reserve(email, time.Now(), false); reserved != 1 {
		t.Fatalf("unexpected reservation count: %d", reserved)
	}
	r := httptest.NewRequest(http.MethodPost, origin+signupPath, strings.NewReader("email=first%40example.test&next=forum"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Accept-Language", "zh-CN")
	w := httptest.NewRecorder()
	a.sendEmailLink(w, r, store.User{}, emailLinkFlow{store.EmailSignup, signupPath, verifyPath, "Create an account"})
	if w.Code != http.StatusOK || w.Header().Get("Content-Language") != "zh-CN" ||
		!strings.Contains(w.Body.String(), `href="/signup?next=forum"`) || !strings.Contains(w.Body.String(), "查看收件箱") {
		t.Fatalf("rate-limited request lost the generic response, language, or destination: %d, %v", w.Code, w.Header())
	}
}
