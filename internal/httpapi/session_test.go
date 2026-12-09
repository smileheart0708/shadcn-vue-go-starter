package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSetRefreshCookieAppliesSecurityAttributes(t *testing.T) {
	t.Parallel()

	service := newCookieTestService()
	rec := httptest.NewRecorder()

	service.set(rec, "refresh-value")

	cookie := findCookie(rec.Result().Cookies(), "refresh_token")
	if cookie.Value != "refresh-value" {
		t.Fatalf("expected cookie value %q, got %q", "refresh-value", cookie.Value)
	}
	if cookie.Path != RefreshCookiePath {
		t.Fatalf("expected cookie path %q, got %q", RefreshCookiePath, cookie.Path)
	}
	if cookie.MaxAge != service.maxAge {
		t.Fatalf("expected max age %d, got %d", service.maxAge, cookie.MaxAge)
	}
	assertRefreshCookieSecurity(t, cookie)
}

func TestClearRefreshCookieAppliesExpiredSecurityAttributes(t *testing.T) {
	t.Parallel()

	service := newCookieTestService()
	rec := httptest.NewRecorder()

	service.clear(rec)

	cookie := findCookie(rec.Result().Cookies(), "refresh_token")
	if cookie.Value != "" {
		t.Fatalf("expected empty cookie value, got %q", cookie.Value)
	}
	if cookie.MaxAge != -1 {
		t.Fatalf("expected max age %d, got %d", -1, cookie.MaxAge)
	}
	assertRefreshCookieSecurity(t, cookie)
}

func newCookieTestService() RefreshCookie {
	return NewRefreshCookie("refresh_token", nil, 30*time.Second)
}

func assertRefreshCookieSecurity(t *testing.T, cookie *http.Cookie) {
	t.Helper()

	if !cookie.HttpOnly {
		t.Fatal("expected refresh cookie to be HttpOnly")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expected SameSite=Lax, got %v", cookie.SameSite)
	}
	if !cookie.Secure {
		t.Fatal("expected refresh cookie to be Secure")
	}
}
