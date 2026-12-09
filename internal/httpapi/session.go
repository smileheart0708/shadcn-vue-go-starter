package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

type RefreshCookie struct {
	name   string
	maxAge int
}

const RefreshCookiePath = "/api/auth"

func NewRefreshCookie(name string, secret []byte, ttl time.Duration) RefreshCookie {
	if name = strings.TrimSpace(name); name != "" {
		return RefreshCookie{name: name, maxAge: int(ttl.Seconds())}
	}

	sum := sha256.Sum256(secret)
	return RefreshCookie{name: "refresh_token_" + hex.EncodeToString(sum[:6]), maxAge: int(ttl.Seconds())}
}

func (c RefreshCookie) read(r *http.Request) (string, error) {
	cookie, err := r.Cookie(c.name)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(cookie.Value) == "" {
		return "", http.ErrNoCookie
	}
	return cookie.Value, nil
}

func (c RefreshCookie) set(w http.ResponseWriter, refreshToken string) {
	http.SetCookie(w, c.cookie(refreshToken, c.maxAge))
}

func (c RefreshCookie) clear(w http.ResponseWriter) {
	http.SetCookie(w, c.cookie("", -1))
}

func (c RefreshCookie) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     c.name,
		Value:    value,
		Path:     RefreshCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   true,
	}
}
