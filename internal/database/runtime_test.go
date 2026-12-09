package database

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"main/internal/account"
	"main/internal/auth"
	"main/internal/authorization"
	"main/internal/setup"
)

func TestOpenRejectsDriverNotCompiledIntoBinary(t *testing.T) {
	t.Parallel()

	const dsn = "postgres://user:secret@example.test/app"
	_, err := Open(context.Background(), Config{
		Driver: "postgres",
		DSN:    dsn,
	})
	if err == nil {
		t.Fatal("expected unsupported driver error")
	}
	if strings.Contains(err.Error(), dsn) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unsupported driver error leaks the DSN: %v", err)
	}
}

func TestRuntimeKeepsDomainWritesAtomic(t *testing.T) {
	t.Parallel()

	runtime := openTestRuntime(t)
	store := runtime.Store
	ctx := context.Background()

	accounts := account.NewService(store, nil)

	input, err := setup.PrepareOwner(ctx, "owner", "owner1234")
	if err != nil {
		t.Fatal(err)
	}
	completed, err := store.CompleteInitialOwner(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := store.GetUserByID(ctx, completed.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.GetState(ctx)
	if err != nil {
		t.Fatalf("get setup state: %v", err)
	}
	if !state.SetupCompleted || state.OwnerUserID == nil || *state.OwnerUserID != owner.ID {
		t.Fatalf("unexpected completed state: %+v", state)
	}
	if _, err := store.CompleteInitialOwner(ctx, input); !errors.Is(err, setup.ErrAlreadyCompleted) {
		t.Fatalf("second setup error = %v, want ErrAlreadyCompleted", err)
	}

	enabled := true
	if _, err := accounts.UpdatePolicies(ctx, account.PolicyUpdate{PublicRegistrationEnabled: &enabled}); err != nil {
		t.Fatalf("enable registration: %v", err)
	}
	if _, err := accounts.UpdatePolicies(ctx, account.PolicyUpdate{SelfServiceAccountDeletionEnabled: &enabled}); err != nil {
		t.Fatalf("enable self-service deletion: %v", err)
	}
	policies, err := accounts.GetPolicies(ctx)
	if err != nil {
		t.Fatalf("get policies: %v", err)
	}
	if !policies.PublicRegistrationEnabled || !policies.SelfServiceAccountDeletionEnabled {
		t.Fatalf("partial policy updates lost a field: %+v", policies)
	}

	user, err := store.CreateUser(ctx, account.CreateUserParams{
		Username:     "member",
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	})
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	if _, err := store.CreateUser(ctx, account.CreateUserParams{
		Username:     "member",
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	}); !errors.Is(err, account.ErrUsernameTaken) {
		t.Fatalf("duplicate user error = %v, want ErrUsernameTaken", err)
	}

	now := time.Now().UTC()
	if err := store.CreateSession(ctx, auth.Session{
		ID:               "disable-session",
		UserID:           user.ID,
		RefreshTokenHash: "hash",
		CreatedAt:        now,
		LastUsedAt:       now,
		ExpiresAt:        now.Add(time.Hour),
		IdleExpiresAt:    now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("create disable session: %v", err)
	}
	if _, err := accounts.SetManagedUserEnabled(ctx, owner, user.ID, false); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	disabledSession, err := store.GetSession(ctx, "disable-session")
	if err != nil {
		t.Fatalf("get disabled session: %v", err)
	}
	if disabledSession.RevokedAt == nil {
		t.Fatal("expected disabling the user to revoke active sessions")
	}

	passwordUser, err := store.CreateUser(ctx, account.CreateUserParams{
		Username:     "password-user",
		PasswordHash: "old-hash",
		Role:         authorization.RoleUser,
	})
	if err != nil {
		t.Fatalf("create password user: %v", err)
	}
	if err := store.CreateSession(ctx, auth.Session{
		ID:               "password-session",
		UserID:           passwordUser.ID,
		RefreshTokenHash: "hash",
		CreatedAt:        now,
		LastUsedAt:       now,
		ExpiresAt:        now.Add(time.Hour),
		IdleExpiresAt:    now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("create password session: %v", err)
	}
	before, err := store.GetAuthRecordByID(ctx, passwordUser.ID)
	if err != nil {
		t.Fatalf("get password user before update: %v", err)
	}
	if err := store.UpdatePasswordAndRevokeSessions(ctx, passwordUser.ID, "new-hash", now); err != nil {
		t.Fatalf("update password and revoke sessions: %v", err)
	}
	after, err := store.GetAuthRecordByID(ctx, passwordUser.ID)
	if err != nil {
		t.Fatalf("get password user after update: %v", err)
	}
	if after.PasswordHash != "new-hash" || after.SecurityVersion != before.SecurityVersion+1 {
		t.Fatalf("password update result = %+v, want the new hash and an incremented security version", after)
	}
	passwordSession, err := store.GetSession(ctx, "password-session")
	if err != nil {
		t.Fatalf("get password session: %v", err)
	}
	if passwordSession.RevokedAt == nil {
		t.Fatal("expected changing the password to revoke active sessions")
	}
}

func openTestRuntime(t *testing.T) *Runtime {
	t.Helper()

	runtime, err := Open(context.Background(), Config{
		Driver: DriverSQLite,
		DSN:    filepath.Join(t.TempDir(), "app.db"),
	})
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if closeErr := runtime.Close(); closeErr != nil {
			t.Fatalf("Close() error = %v", closeErr)
		}
	})
	return runtime
}
