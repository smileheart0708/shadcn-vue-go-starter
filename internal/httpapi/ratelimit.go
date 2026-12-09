package httpapi

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	authRateLimitWindow = time.Minute
	// Per direct peer address. A fixed window is enough here: the goal is to cap
	// Argon2 work from one source, not to meter traffic precisely.
	loginAttemptsPerWindow    = 10
	registerAttemptsPerWindow = 3
)

type authRateLimitBucket struct {
	count   int
	resetAt time.Time
}

type authRateLimiter struct {
	mu          sync.Mutex
	buckets     map[string]authRateLimitBucket
	now         func() time.Time
	lastCleanup time.Time
}

func newAuthRateLimiter() *authRateLimiter {
	return &authRateLimiter{
		buckets: make(map[string]authRateLimitBucket),
		now:     time.Now,
	}
}

func (l *authRateLimiter) allow(key string, limit int) (bool, time.Duration) {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.lastCleanup.IsZero() || now.Sub(l.lastCleanup) >= authRateLimitWindow {
		for candidate, bucket := range l.buckets {
			if !now.Before(bucket.resetAt) {
				delete(l.buckets, candidate)
			}
		}
		l.lastCleanup = now
	}

	bucket, exists := l.buckets[key]
	if !exists || !now.Before(bucket.resetAt) {
		l.buckets[key] = authRateLimitBucket{count: 1, resetAt: now.Add(authRateLimitWindow)}
		return true, 0
	}
	if bucket.count >= limit {
		return false, bucket.resetAt.Sub(now)
	}

	bucket.count++
	l.buckets[key] = bucket
	return true, 0
}

// shortcut: buckets key off the direct peer address. Add trusted-proxy handling
// before deploying this behind Cloudflare or another reverse proxy.
func (api *API) allowAuthAttempt(w http.ResponseWriter, r *http.Request, key string, limit int) bool {
	if api.authLimiter == nil {
		return true
	}

	allowed, retryAfter := api.authLimiter.allow(key, limit)
	if allowed {
		return true
	}

	seconds := int(retryAfter / time.Second)
	if retryAfter%time.Second != 0 {
		seconds++
	}
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeError(w, r, CodeRateLimited)
	return false
}
