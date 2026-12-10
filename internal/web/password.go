package web

import (
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	passwordMinLength = 7
	passwordMaxBytes  = 512
	passwordSaltBytes = 16
	passwordKeyBytes  = 32
	passwordVersion   = 1
)

func passwordRule(lang language) string {
	return fmt.Sprintf(lang.T("Use at least %d characters for your password.", "请使用至少 %d 个字符的密码。"), passwordMinLength)
}

// Bound memory and CPU even when requests arrive for many different emails.
var passwordWork = make(chan struct{}, 2)

func validNewPassword(password string) bool {
	return len(password) <= passwordMaxBytes && utf8.ValidString(password) && utf8.RuneCountInString(password) >= passwordMinLength
}

func passwordKey(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, passwordKeyBytes)
}

func hashPassword(password string) []byte {
	salt := make([]byte, passwordSaltBytes)
	rand.Read(salt)
	return append(append([]byte{passwordVersion}, salt...), passwordKey(password, salt)...)
}

func checkPassword(password string, hash []byte) bool {
	valid := len(hash) == 1+passwordSaltBytes+passwordKeyBytes && hash[0] == passwordVersion
	if !valid {
		// Unavailable accounts do the same work without accepting any password.
		hash = make([]byte, 1+passwordSaltBytes+passwordKeyBytes)
	}
	match := subtle.ConstantTimeCompare(passwordKey(password, hash[1:1+passwordSaltBytes]), hash[1+passwordSaltBytes:])
	return valid && match == 1
}

// Per-address limits, separate from the concurrency limit for hashing, so no
// shared cooldown can lock everyone out of sign-in.
type passwordLimiter struct {
	mu     sync.Mutex
	minute time.Time
	emails map[string]passwordAttempts
}

type passwordAttempts struct {
	until time.Time
	count int
}

func (l *passwordLimiter) allow(email string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if minute := now.Truncate(time.Minute); minute.After(l.minute) {
		l.minute = minute
		for email, tries := range l.emails {
			if !now.Before(tries.until) {
				delete(l.emails, email)
			}
		}
	}
	tries := l.emails[email]
	if !now.Before(tries.until) {
		tries = passwordAttempts{until: now.Add(10 * time.Minute)}
	}
	if tries.count >= 8 {
		return false
	}
	if l.emails == nil {
		l.emails = make(map[string]passwordAttempts)
	}
	tries.count++
	l.emails[email] = tries
	return true
}

func (l *passwordLimiter) clear(email string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.emails, email)
}
