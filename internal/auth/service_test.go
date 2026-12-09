package auth

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"main/internal/accountpolicies"
	"main/internal/authorization"
	"main/internal/identity"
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

// CreateManagedUser owns password validation for the administrative path. The zero-value
// service is enough: the length check runs before any repository access.
func TestCreateManagedUserRejectsShortPassword(t *testing.T) {
	t.Parallel()

	service := &Service{}
	_, err := service.CreateManagedUser(context.Background(), CreateManagedUserParams{
		Username: "alice",
		Password: strings.Repeat("a", MinPasswordLength-1),
	})

	if !errors.Is(err, ErrPasswordTooShort) {
		t.Fatalf("expected ErrPasswordTooShort, got %v", err)
	}
}

// The handler used to check the username first; validation moved into the service must
// keep that order so two invalid fields still answer username_required, and the expensive
// Argon2 hash is not paid for an invalid username.
func TestCreateManagedUserValidatesUsernameBeforePassword(t *testing.T) {
	t.Parallel()

	service := &Service{}
	_, err := service.CreateManagedUser(context.Background(), CreateManagedUserParams{
		Username: "   ",
		Password: strings.Repeat("a", MinPasswordLength-1),
	})

	if !errors.Is(err, identity.ErrUsernameRequired) {
		t.Fatalf("expected identity.ErrUsernameRequired, got %v", err)
	}

	_, err = service.CreateManagedUser(context.Background(), CreateManagedUserParams{
		Username: "alice@example.com",
		Password: strings.Repeat("a", MinPasswordLength-1),
	})
	if !errors.Is(err, identity.ErrUsernameInvalid) {
		t.Fatalf("expected identity.ErrUsernameInvalid, got %v", err)
	}
}

// The UI states the rule as "at least 8 characters", so the server has to count
// characters. 密码密 is 3 characters but 9 bytes, which passed a byte-based bound while
// the browser refused to submit it; nothing else notices the unit until a non-ASCII
// password is tried, so both directions are pinned here.
func TestValidateNewAccountCountsPasswordCharacters(t *testing.T) {
	t.Parallel()

	tooShort := []string{
		"密码密",                                    // 3 characters, 9 bytes
		"密码密码",                                   // 4 characters, 12 bytes
		strings.Repeat("a", MinPasswordLength-1), // ASCII must keep working
	}
	for _, password := range tooShort {
		if err := ValidateNewAccount("alice", password); !errors.Is(err, ErrPasswordTooShort) {
			t.Fatalf("expected %q to be rejected as too short, got %v", password, err)
		}
	}

	if err := ValidateNewAccount("alice", "密码密码密码密码"); err != nil {
		t.Fatalf("expected eight characters to be accepted, got %v", err)
	}
}

// managedUserRepositoryStub only implements CreateUser; the embedded interface makes any
// other repository call panic, which is what a test wants.
type managedUserRepositoryStub struct {
	identity.Repository
	params identity.CreateUserParams
}

func (s *managedUserRepositoryStub) CreateUser(_ context.Context, params identity.CreateUserParams) (identity.User, error) {
	s.params = params
	return identity.User{
		ID:       42,
		Username: params.Username,
		Email:    params.Email,
		Role:     params.Role,
		Status:   identity.StatusActive,
	}, nil
}

// Administrative creation always produces a plain user and stores only the hash. Both are
// pinned so a future change cannot start accepting a role from the request or persist the
// plaintext password.
func TestCreateManagedUserCreatesPlainUserWithHashedPassword(t *testing.T) {
	t.Parallel()

	repository := &managedUserRepositoryStub{}
	service := &Service{identities: identity.NewService(repository)}
	email := "  Alice@Example.COM "
	password := "correct horse battery staple"

	created, err := service.CreateManagedUser(context.Background(), CreateManagedUserParams{
		Username: "  alice  ",
		Email:    &email,
		Password: password,
	})
	if err != nil {
		t.Fatalf("CreateManagedUser() error = %v", err)
	}

	if repository.params.Role != identity.RoleUser {
		t.Fatalf("role = %q, want %q", repository.params.Role, identity.RoleUser)
	}
	if repository.params.Username != "alice" {
		t.Fatalf("username = %q, want the normalized value", repository.params.Username)
	}
	if repository.params.Email == nil || *repository.params.Email != "alice@example.com" {
		t.Fatalf("email = %v, want the normalized value", repository.params.Email)
	}
	if repository.params.PasswordHash == "" || repository.params.PasswordHash == password {
		t.Fatal("expected a password hash, not the plaintext password")
	}
	matches, err := VerifyPassword(t.Context(), password, repository.params.PasswordHash)
	if err != nil {
		t.Fatalf("VerifyPassword() error = %v", err)
	}
	if !matches {
		t.Fatal("expected the stored hash to verify the original password")
	}
	if created.ID != 42 || created.Role != identity.RoleUser {
		t.Fatalf("created user = %+v, want the repository result", created)
	}
}

type refreshTestSessions struct {
	SessionRepository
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

type refreshTestIdentity struct {
	identity.Repository
	user identity.User
}

func (f *refreshTestIdentity) GetUserByID(_ context.Context, _ int64) (identity.User, error) {
	return f.user, nil
}

type refreshTestPolicies struct {
	accountpolicies.Repository
}

func (f *refreshTestPolicies) GetPolicies(_ context.Context) (accountpolicies.Policies, error) {
	return accountpolicies.Policies{PublicRegistrationEnabled: true}, nil
}

func newRefreshTestService(sessions *refreshTestSessions) *Service {
	return NewService(Options{Secret: []byte("test-secret")}, sessions,
		identity.NewService(&refreshTestIdentity{user: identity.User{
			ID: 1, Role: identity.RoleUser, Status: identity.StatusActive, SecurityVersion: 1,
		}}),
		authorization.NewService(),
		accountpolicies.NewService(&refreshTestPolicies{}),
	)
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
