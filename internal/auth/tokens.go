package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"main/internal/account"
)

func randomTokenComponent(bytes int) (string, error) {
	buffer := make([]byte, bytes)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("auth: generate secure token: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}

func composeRefreshToken(sessionID string, secret string) string {
	return sessionID + "." + secret
}

func refreshSessionID(rawToken string) (string, error) {
	sessionID, secret, ok := strings.Cut(strings.TrimSpace(rawToken), ".")
	if !ok || sessionID == "" || secret == "" {
		return "", ErrInvalidRefreshToken
	}
	return sessionID, nil
}

func hashRefreshToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

type accessClaims struct {
	SessionID       string `json:"sid"`
	SecurityVersion int64  `json:"sv"`
	jwt.RegisteredClaims
}

func (s *Service) parseAccessToken(token string) (Principal, error) {
	parsed, err := jwt.ParseWithClaims(token, &accessClaims{}, func(token *jwt.Token) (any, error) {
		if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, ErrInvalidToken
		}
		return s.secret, nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil {
		return Principal{}, ErrInvalidToken
	}

	claims, ok := parsed.Claims.(*accessClaims)
	if !ok {
		return Principal{}, ErrInvalidToken
	}

	userID, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil || userID <= 0 || claims.SecurityVersion <= 0 || strings.TrimSpace(claims.SessionID) == "" {
		return Principal{}, ErrInvalidToken
	}

	return Principal{
		UserID:          userID,
		SessionID:       claims.SessionID,
		SecurityVersion: claims.SecurityVersion,
	}, nil
}

func (s *Service) issueAccessToken(user account.User, sessionID string) (string, time.Time, error) {
	now := time.Now().UTC()
	expiresAt := now.Add(s.ttl)

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims{
		SessionID:       sessionID,
		SecurityVersion: user.SecurityVersion,
		Subject:         strconv.FormatInt(user.ID, 10),
		IssuedAt:        jwt.NewNumericDate(now),
		NotBefore:       jwt.NewNumericDate(now),
		ExpiresAt:       jwt.NewNumericDate(expiresAt),
	})

	encoded, err := token.SignedString(s.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("auth: sign access token: %w", err)
	}
	return encoded, expiresAt, nil
}

// constantTimeHashEqual compares two token hashes without leaking their equality timing.
func constantTimeHashEqual(stored string, presented string) bool {
	return subtle.ConstantTimeCompare([]byte(stored), []byte(presented)) == 1
}
