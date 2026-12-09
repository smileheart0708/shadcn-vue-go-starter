package auth

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"main/internal/account"
	"main/internal/authorization"
)

// The refresh handler decides between 401 (drop the cookie) and 500 (keep it so a later
// page load can recover) with this predicate. Missing an error here means a real failure
// is reported as an expired session, so every session error is listed explicitly.
func TestIsSessionInvalidError(t *testing.T) {
	t.Parallel()

	sessionErrors := []error{
		ErrInvalidRefreshToken,
		ErrTokenReuseDetected,
		ErrRefreshTokenRevoked,
		ErrRefreshTokenExpired,
		ErrAccountDisabled,
	}
	for _, err := range sessionErrors {
		if !IsSessionInvalidError(err) {
			t.Fatalf("expected %v to be classified as a session error", err)
		}
	}

	infrastructureErrors := []error{
		ErrInvalidCredentials,
		ErrSessionNotFound,
		errors.New("database is down"),
	}
	for _, err := range infrastructureErrors {
		if IsSessionInvalidError(err) {
			t.Fatalf("expected %v to be classified as an infrastructure failure", err)
		}
	}

	if IsSessionInvalidError(nil) {
		t.Fatal("expected nil not to be classified as a session error")
	}
}

type refreshTestSessions struct {
	Repository
	session Session
	revoked []string
}

func (f *refreshTestSessions) GetSession(_ context.Context, sessionID string) (Session, error) {
	if f.session.ID == "" || f.session.ID != sessionID {
		return Session{}, ErrSessionNotFound
	}
	return f.session, nil
}

func (f *refreshTestSessions) RotateSession(_ context.Context, _ string, _ string, nextHash string, _ time.Time, _ time.Time, _ time.Duration) (bool, error) {
	f.session.RefreshTokenHash = nextHash
	f.session.PrevTokenHash = nil
	f.session.PrevTokenValidUntil = nil
	return true, nil
}

func (f *refreshTestSessions) RevokeSession(_ context.Context, _ string, reason string, _ time.Time) error {
	f.revoked = append(f.revoked, reason)
	return nil
}

func (*refreshTestSessions) GetUserBasicByID(context.Context, int64) (account.User, error) {
	return account.User{ID: 1, Role: authorization.RoleUser, Status: account.StatusActive, SecurityVersion: 1}, nil
}
func (*refreshTestSessions) GetPolicies(context.Context) (account.Policies, error) {
	return account.Policies{PublicRegistrationEnabled: true}, nil
}
func newRefreshTestService(sessions *refreshTestSessions) *Service {
	return NewService(Options{Secret: []byte("test-secret")}, sessions)
}

func activeSessionFor() Session {
	now := time.Now().UTC()
	return Session{
		ID:               "sid",
		UserID:           1,
		RefreshTokenHash: hashRefreshToken("sid.current-secret"),
		CreatedAt:        now,
		LastUsedAt:       now,
		ExpiresAt:        now.Add(time.Hour),
		IdleExpiresAt:    now.Add(time.Hour),
	}
}

// An unknown token must not revoke: the session id is public in the access token's sid
// claim, so a bare id must not let a holder log the user out.
func TestRefreshTreatsUnknownTokenAsInvalidWithoutRevoking(t *testing.T) {
	t.Parallel()

	sessions := &refreshTestSessions{session: activeSessionFor()}
	service := newRefreshTestService(sessions)

	if _, err := service.Refresh(context.Background(), "sid.garbage-secret"); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Fatalf("Refresh(unknown) error = %v, want ErrInvalidRefreshToken", err)
	}
	if len(sessions.revoked) != 0 {
		t.Fatalf("revoked = %v, want none", sessions.revoked)
	}
}

// Replaying the previous token after its grace window is genuine reuse and revokes.
func TestRefreshRevokesOnExpiredPreviousToken(t *testing.T) {
	t.Parallel()

	sessions := &refreshTestSessions{session: activeSessionFor()}
	past := time.Now().UTC().Add(-time.Hour)
	previousHash := hashRefreshToken("sid.old-secret")
	sessions.session.PrevTokenHash = &previousHash
	sessions.session.PrevTokenValidUntil = &past
	service := newRefreshTestService(sessions)

	if _, err := service.Refresh(context.Background(), "sid.old-secret"); !errors.Is(err, ErrTokenReuseDetected) {
		t.Fatalf("Refresh(expired previous) error = %v, want ErrTokenReuseDetected", err)
	}
	if !slices.Contains(sessions.revoked, "token_reuse_detected") {
		t.Fatalf("revoked = %v, want token_reuse_detected", sessions.revoked)
	}
}

// Replaying the previous token inside the grace window rotates instead of revoking.
func TestRefreshAcceptsPreviousTokenWithinGrace(t *testing.T) {
	t.Parallel()

	sessions := &refreshTestSessions{session: activeSessionFor()}
	future := time.Now().UTC().Add(time.Minute)
	previousHash := hashRefreshToken("sid.old-secret")
	sessions.session.PrevTokenHash = &previousHash
	sessions.session.PrevTokenValidUntil = &future
	service := newRefreshTestService(sessions)

	result, err := service.Refresh(context.Background(), "sid.old-secret")
	if err != nil {
		t.Fatalf("Refresh(previous within grace) error = %v", err)
	}
	if result.AccessToken == "" {
		t.Fatal("expected an access token on in-grace refresh")
	}
	if len(sessions.revoked) != 0 {
		t.Fatalf("revoked = %v, want none", sessions.revoked)
	}
}

// Logout only revokes when the cookie's secret matches; a wrong secret is a no-op so a
// bare, leaked session id cannot end the session.
func TestLogoutRequiresMatchingSecret(t *testing.T) {
	t.Parallel()

	sessions := &refreshTestSessions{session: activeSessionFor()}
	service := newRefreshTestService(sessions)

	if err := service.Logout(context.Background(), "sid.wrong-secret"); err != nil {
		t.Fatalf("Logout(wrong secret) error = %v", err)
	}
	if len(sessions.revoked) != 0 {
		t.Fatalf("revoked = %v, want none for a wrong secret", sessions.revoked)
	}

	if err := service.Logout(context.Background(), "sid.current-secret"); err != nil {
		t.Fatalf("Logout(correct secret) error = %v", err)
	}
	if !slices.Contains(sessions.revoked, "logout") {
		t.Fatalf("revoked = %v, want logout", sessions.revoked)
	}
}
