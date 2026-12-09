package account

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"main/internal/avatar"
)

type updateProfileStub struct {
	Repository

	called   bool
	username string
}

func (s *updateProfileStub) UpdateProfile(_ context.Context, _ int64, username string, _ *string) (User, error) {
	s.called = true
	s.username = username
	return User{ID: 1, Username: username}, nil
}

// UpdateProfile owns the only write path to the username column, so it must reject a
// blank one itself: handlers no longer pre-check it, and UpdateManagedUser relies on
// this method instead of repeating the rule.
func TestUpdateProfileRejectsBlankUsernameBeforeRepository(t *testing.T) {
	t.Parallel()

	repository := &updateProfileStub{}
	service := NewService(repository, nil)

	if _, err := service.UpdateProfile(context.Background(), 1, "   ", nil); !errors.Is(err, ErrUsernameRequired) {
		t.Fatalf("UpdateProfile(blank) error = %v, want ErrUsernameRequired", err)
	}
	invalidEmail := "a@b"
	if _, err := service.UpdateProfile(context.Background(), 1, "alice", &invalidEmail); !errors.Is(err, ErrEmailInvalid) {
		t.Fatalf("UpdateProfile(invalid email) error = %v, want ErrEmailInvalid", err)
	}
	if repository.called {
		t.Fatal("expected validation to stop before the repository")
	}
}

func TestValidateUsername(t *testing.T) {
	t.Parallel()

	valid := []string{
		"a",
		"ab",
		"alice",
		"Alice-01",
		"a.b_c-d",
		"a..b",
		strings.Repeat("a", 32),
	}
	for _, username := range valid {
		if err := ValidateUsername(username); err != nil {
			t.Errorf("expected %q to be accepted, got %v", username, err)
		}
	}

	invalid := []string{
		"alice@example.com",
		"alice bob",
		"alice!",
		"alice/",
		".alice",
		"alice.",
		"-alice",
		"alice-",
		"_alice",
		"alice_",
		"中文",
		"😀",
		"ali\nce",
		"ad\u200Bmin",
		"admin\u202Egnp.exe",
		strings.Repeat("a", 33),
	}
	for _, username := range invalid {
		if err := ValidateUsername(username); !errors.Is(err, ErrUsernameInvalid) {
			t.Errorf("expected %q to be rejected, got %v", username, err)
		}
	}

	if err := ValidateUsername("   "); !errors.Is(err, ErrUsernameRequired) {
		t.Fatalf("blank username error = %v, want ErrUsernameRequired", err)
	}
}

// The Go pattern is a port of zod's z.email(), which the frontend uses on form input.
// These cases pin the differences that matter: a bare domain is not enough, the local
// part may not contain consecutive dots, and the TLD is at least two letters.
func TestEmailPatternMatchesFrontendValidation(t *testing.T) {
	t.Parallel()

	valid := []string{
		"alice@example.com",
		"a.b+tag@example.co.uk",
		"o'hara@example.com",
		"alice@example-.com", // zod accepts a trailing hyphen in a label
		"a@b.co",
	}
	for _, email := range valid {
		if !emailPattern.MatchString(email) {
			t.Errorf("expected %q to be accepted", email)
		}
	}

	invalid := []string{
		"a@b",
		"alice@example",
		"alice..b@example.com",
		"alice@example..com",
		".alice@example.com",
		"alice.@example.com",
		"alice@example.c",
		"alice@example.c0m",
		"alice@example.中国",
	}
	for _, email := range invalid {
		if emailPattern.MatchString(email) {
			t.Errorf("expected %q to be rejected", email)
		}
	}
}

type uncertainAvatarSwap struct {
	Repository
	name string
	err  error
}

func (s *uncertainAvatarSwap) SwapAvatar(_ context.Context, _ int64, name string) (User, *string, error) {
	s.name = name
	return User{}, nil, s.err
}

func TestReplaceAvatarKeepsFileOnUncertainCommit(t *testing.T) {
	t.Parallel()
	files := avatar.New(t.TempDir())
	repo := &uncertainAvatarSwap{err: errors.New("commit acknowledgement lost")}
	_, err := NewService(repo, files).ReplaceAvatar(t.Context(), 1, []byte("\x89PNG\r\n\x1a\n"))
	if !errors.Is(err, repo.err) {
		t.Fatalf("ReplaceAvatar error = %v", err)
	}
	path, err := files.Path(repo.name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("possibly referenced avatar: %v", err)
	}
}
