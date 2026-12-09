package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAuthRateLimiterFixedWindow(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0)
	limiter := &authRateLimiter{
		buckets: make(map[string]authRateLimitBucket),
		now:     func() time.Time { return now },
	}

	if allowed, _ := limiter.allow("login:203.0.113.10", 2); !allowed {
		t.Fatal("expected the first request to be allowed")
	}
	if allowed, _ := limiter.allow("login:203.0.113.10", 2); !allowed {
		t.Fatal("expected the second request to be allowed")
	}

	allowed, retryAfter := limiter.allow("login:203.0.113.10", 2)
	if allowed || retryAfter <= 0 {
		t.Fatalf("expected the third request to be rejected with a retry delay, got allowed=%v retryAfter=%v", allowed, retryAfter)
	}

	now = now.Add(59 * time.Second)
	if allowed, _ := limiter.allow("login:203.0.113.10", 2); allowed {
		t.Fatal("expected the window to stay closed before its reset time")
	}

	now = now.Add(2 * time.Second)
	if allowed, _ := limiter.allow("login:203.0.113.10", 2); !allowed {
		t.Fatal("expected the window to reopen after its reset time")
	}
}

func TestRegisterRateLimitReturns429(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)
	updateSystemSettings(t, ctx, ownerSession.AccessToken, `{"publicRegistrationEnabled":true}`)

	for range registerAttemptsPerWindow {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/register", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		ctx.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected status %d before the limit, got %d: %s", http.StatusBadRequest, rec.Code, rec.Body.String())
		}
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/register", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected status %d at the limit, got %d: %s", http.StatusTooManyRequests, rec.Code, rec.Body.String())
	}
	decodeErrorCode(t, rec.Body.Bytes(), string(CodeRateLimited))
}

func TestLoginRateLimitReturns429(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	performSetup(t, ctx)

	for range loginAttemptsPerWindow - 1 {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/login", strings.NewReader(`{"identifier":"owner","password":"wrong-password"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		ctx.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected status %d before the limit, got %d: %s", http.StatusUnauthorized, rec.Code, rec.Body.String())
		}
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/login", strings.NewReader(`{"identifier":"owner","password":"wrong-password"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected status %d at the limit, got %d: %s", http.StatusTooManyRequests, rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("expected a Retry-After header on the rate-limited response")
	}
	decodeErrorCode(t, rec.Body.Bytes(), string(CodeRateLimited))
}
