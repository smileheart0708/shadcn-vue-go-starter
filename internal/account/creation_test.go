package account

import (
	"context"
	"errors"
	"strings"
	"testing"

	"main/internal/authorization"
	"main/internal/password"
)

// CreateManagedUser owns password validation for the administrative path. The zero-value
// service is enough: the length check runs before any repository access.
func TestCreateManagedUserRejectsShortPassword(t *testing.T) {
	t.Parallel()

	service := &Service{}
	_, err := service.CreateManagedUser(context.Background(), User{Role: authorization.RoleOwner}, NewUser{
		Username: "alice",
		Password: strings.Repeat("a", password.MinLength-1),
	})

	if !errors.Is(err, password.ErrTooShort) {
		t.Fatalf("expected password.ErrTooShort, got %v", err)
	}
}

// The handler used to check the username first; validation moved into the service must
// keep that order so two invalid fields still answer username_required, and the expensive
// Argon2 hash is not paid for an invalid username.
func TestCreateManagedUserValidatesUsernameBeforePassword(t *testing.T) {
	t.Parallel()

	service := &Service{}
	_, err := service.CreateManagedUser(context.Background(), User{Role: authorization.RoleOwner}, NewUser{
		Username: "   ",
		Password: strings.Repeat("a", password.MinLength-1),
	})

	if !errors.Is(err, ErrUsernameRequired) {
		t.Fatalf("expected ErrUsernameRequired, got %v", err)
	}

	_, err = service.CreateManagedUser(context.Background(), User{Role: authorization.RoleOwner}, NewUser{
		Username: "alice@example.com",
		Password: strings.Repeat("a", password.MinLength-1),
	})
	if !errors.Is(err, ErrUsernameInvalid) {
		t.Fatalf("expected ErrUsernameInvalid, got %v", err)
	}
}

// The UI states the rule as "at least 8 characters", so the server has to count
// characters. 密码密 is 3 characters but 9 bytes, which passed a byte-based bound while
// the browser refused to submit it; nothing else notices the unit until a non-ASCII
// password is tried, so both directions are pinned here.
func TestValidateNewAccountCountsPasswordCharacters(t *testing.T) {
	t.Parallel()

	tooShort := []string{
		"密码密",  // 3 characters, 9 bytes
		"密码密码", // 4 characters, 12 bytes
		strings.Repeat("a", password.MinLength-1), // ASCII must keep working
	}
	for _, value := range tooShort {
		if err := ValidateNewAccount("alice", value); !errors.Is(err, password.ErrTooShort) {
			t.Fatalf("expected %q to be rejected as too short, got %v", value, err)
		}
	}

	if err := ValidateNewAccount("alice", "密码密码密码密码"); err != nil {
		t.Fatalf("expected eight characters to be accepted, got %v", err)
	}
}

// managedUserRepositoryStub only implements CreateUser; the embedded interface makes any
// other repository call panic, which is what a test wants.
type managedUserRepositoryStub struct {
	Repository
	params CreateUserParams
}

func (s *managedUserRepositoryStub) CreateUser(_ context.Context, params CreateUserParams) (User, error) {
	s.params = params
	return User{
		ID:       42,
		Username: params.Username,
		Email:    params.Email,
		Role:     params.Role,
		Status:   StatusActive,
	}, nil
}

// Administrative creation always produces a plain user and stores only the hash. Both are
// pinned so a future change cannot start accepting a role from the request or persist the
// plaintext password.
func TestCreateManagedUserCreatesPlainUserWithHashedPassword(t *testing.T) {
	t.Parallel()

	repository := &managedUserRepositoryStub{}
	service := NewService(repository, nil)
	email := "  Alice@Example.COM "
	plain := "correct horse battery staple"

	created, err := service.CreateManagedUser(context.Background(), User{Role: authorization.RoleOwner}, NewUser{
		Username: "  alice  ",
		Email:    &email,
		Password: plain,
	})
	if err != nil {
		t.Fatalf("CreateManagedUser() error = %v", err)
	}

	if repository.params.Role != authorization.RoleUser {
		t.Fatalf("role = %q, want %q", repository.params.Role, authorization.RoleUser)
	}
	if repository.params.Username != "alice" {
		t.Fatalf("username = %q, want the normalized value", repository.params.Username)
	}
	if repository.params.Email == nil || *repository.params.Email != "alice@example.com" {
		t.Fatalf("email = %v, want the normalized value", repository.params.Email)
	}
	if repository.params.PasswordHash == "" || repository.params.PasswordHash == plain {
		t.Fatal("expected a password hash, not the plaintext password")
	}
	matches, err := password.Verify(t.Context(), plain, repository.params.PasswordHash)
	if err != nil {
		t.Fatalf("VerifyPassword() error = %v", err)
	}
	if !matches {
		t.Fatal("expected the stored hash to verify the original password")
	}
	if created.ID != 42 || created.Role != authorization.RoleUser {
		t.Fatalf("created user = %+v, want the repository result", created)
	}
}
