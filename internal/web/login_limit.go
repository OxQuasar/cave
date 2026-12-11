package web

import (
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	accountEmailDailyLimit = 50 // Separate budgets for new/pending users and members/roots.
	emailCooldown          = time.Minute
	emailHourlyLimit       = 3
	emailIPWindow          = 15 * time.Minute
	emailIPLimit           = 5
	maxEmailIPBuckets      = 8192 // Per route, to bound memory under high-cardinality traffic.
)

// The public MVP runs one process. This mail budget resets at midnight UTC or
// on restart; the rolling per-address history is shared across both flows.
type loginLimiter struct {
	mu    sync.Mutex
	day   time.Time
	count [2]int
	sends map[string][]time.Time
}

// reserve returns the updated daily count in the caller's pool, or zero if blocked.
func (l *loginLimiter) reserve(email string, now time.Time, member bool) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	day := now.UTC().Truncate(24 * time.Hour)
	if day.After(l.day) {
		l.day, l.count = day, [2]int{}
	}
	pool := 0
	if member {
		pool = 1
	}
	if l.count[pool] >= accountEmailDailyLimit {
		return 0
	}
	sends := recentRequests(l.sends[email], now.Add(-time.Hour))
	if len(sends) >= emailHourlyLimit || (len(sends) > 0 && now.Sub(sends[len(sends)-1]) < emailCooldown) {
		return 0
	}
	// Successful reservations are bounded by the two daily budgets.
	for key, times := range l.sends {
		if !times[len(times)-1].After(now.Add(-time.Hour)) {
			delete(l.sends, key)
		}
	}
	if l.sends == nil {
		l.sends = make(map[string][]time.Time)
	}
	l.sends[email] = append(sends, now)
	l.count[pool]++
	return l.count[pool]
}

type emailIPLimiter struct {
	mu        sync.Mutex
	nextSweep time.Time
	requests  map[netip.Addr][]time.Time
}

func (l *emailIPLimiter) allow(ip netip.Addr, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()

	cutoff := now.Add(-emailIPWindow)
	if !now.Before(l.nextSweep) {
		for key, times := range l.requests {
			if !times[len(times)-1].After(cutoff) {
				delete(l.requests, key)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}
	previous, known := l.requests[ip]
	if !known && len(l.requests) >= maxEmailIPBuckets {
		return l.nextSweep.Sub(now)
	}
	times := recentRequests(previous, cutoff)
	if len(times) >= emailIPLimit {
		return times[0].Add(emailIPWindow).Sub(now)
	}
	if l.requests == nil {
		l.requests = make(map[netip.Addr][]time.Time)
	}
	l.requests[ip] = append(times, now)
	return 0
}

func recentRequests(times []time.Time, cutoff time.Time) []time.Time {
	for len(times) != 0 && !times[0].After(cutoff) {
		times = times[1:]
	}
	return times
}

// Only opt in when the app listener is private behind a proxy that appends
// its actual peer (as Caddy does). Earlier hops are never used as the key.
func emailClientIP(r *http.Request, trustProxy bool) netip.Addr {
	if forwarded := r.Header.Values("X-Forwarded-For"); trustProxy && len(forwarded) > 0 {
		last := forwarded[len(forwarded)-1]
		if ip, err := netip.ParseAddr(strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:])); err == nil {
			return ip.WithZone("").Unmap()
		}
	}
	peer, _ := netip.ParseAddrPort(r.RemoteAddr)
	return peer.Addr().WithZone("").Unmap()
}
