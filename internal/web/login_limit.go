package web

import (
	"sync"
	"time"
)

// The public MVP runs one process. Bound outbound SMTP use without trusting
// forwarded client IPs. This throttle resets on restart; the relay enforces its
// own account quota independently.
type loginLimiter struct {
	mu    sync.Mutex
	day   time.Time
	count int
	last  map[string]time.Time
}

const (
	loginDailyLimit      = 70
	entryLoginDailyLimit = 30
	loginCooldown        = time.Minute
)

// reserve returns zero when an attempt is allowed, or how long to wait.
func (l *loginLimiter) reserve(email string, now time.Time, dailyLimit int) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()

	day := now.UTC().Truncate(24 * time.Hour)
	if day.After(l.day) {
		l.day, l.count = day, 0
	}
	if l.count >= dailyLimit {
		return l.day.Add(24 * time.Hour).Sub(now)
	}
	if until := l.last[email]; now.Before(until) {
		return until.Sub(now)
	}
	if l.last == nil {
		l.last = make(map[string]time.Time)
	}
	for key, until := range l.last {
		if !now.Before(until) {
			delete(l.last, key)
		}
	}
	l.last[email] = now.Add(loginCooldown)
	l.count++
	return 0
}
