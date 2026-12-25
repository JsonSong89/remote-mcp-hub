package hub

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type ipBucket struct {
	failures  int
	windowEnd time.Time
}

// AuthRateLimiter limits repeated failed MCP authentication attempts per client IP.
type AuthRateLimiter struct {
	mu           sync.Mutex
	maxPerMinute int
	buckets      map[string]*ipBucket
	lastPrune    time.Time
}

// NewAuthRateLimiter creates a per-IP failed-auth limiter.
// Setting maxPerMinute <= 0 disables rate limiting.
func NewAuthRateLimiter(maxPerMinute int) *AuthRateLimiter {
	return &AuthRateLimiter{
		maxPerMinute: maxPerMinute,
		buckets:      make(map[string]*ipBucket),
		lastPrune:    time.Now(),
	}
}

// IsBlocked reports whether ip has exceeded its failure budget in the current window.
func (l *AuthRateLimiter) IsBlocked(ip string) bool {
	if l == nil || l.maxPerMinute <= 0 {
		return false
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.buckets[ip]
	if !ok {
		return false
	}
	if now.After(b.windowEnd) {
		delete(l.buckets, ip)
		return false
	}
	return b.failures >= l.maxPerMinute
}

// RecordFailure increments the failure count for ip and returns whether ip is now blocked.
func (l *AuthRateLimiter) RecordFailure(ip string) bool {
	if l == nil || l.maxPerMinute <= 0 {
		return false
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.lastPrune) > 2*time.Minute {
		for k, v := range l.buckets {
			if now.After(v.windowEnd) {
				delete(l.buckets, k)
			}
		}
		l.lastPrune = now
	}

	b, ok := l.buckets[ip]
	if !ok || now.After(b.windowEnd) {
		b = &ipBucket{windowEnd: now.Add(time.Minute)}
		l.buckets[ip] = b
	}
	b.failures++
	return b.failures >= l.maxPerMinute
}

// ClientIP extracts the caller IP address, honoring X-Forwarded-For only when trustProxy is true.
func ClientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			if first, _, ok := strings.Cut(xff, ","); ok {
				return strings.TrimSpace(first)
			}
			return xff
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
