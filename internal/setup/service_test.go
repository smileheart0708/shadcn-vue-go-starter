package setup_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"main/internal/account"
	"main/internal/database"
	"main/internal/setup"
)

func TestCompleteOnlyRunsOnceAndPersistsOwner(t *testing.T) {
	t.Parallel()

	runtime, err := database.Open(context.Background(), database.Config{
		Driver: database.DriverSQLite,
		DSN:    filepath.Join(t.TempDir(), "app.db"),
	})
	if err != nil {
		t.Fatalf("failed to open database: %v", err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Fatalf("failed to close database: %v", err)
		}
	})

	input, err := setup.PrepareOwner(t.Context(), "owner", "owner1234")
	if err != nil {
		t.Fatal(err)
	}
	completed, err := runtime.Store.CompleteInitialOwner(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := runtime.Store.GetUserByID(t.Context(), completed.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	if owner.Email != nil {
		t.Fatalf("expected setup owner email to be nil, got %q", *owner.Email)
	}
	if owner.Role != "owner" {
		t.Fatalf("expected owner role, got %+v", owner.Role)
	}

	_, err = runtime.Store.CompleteInitialOwner(t.Context(), input)
	if !errors.Is(err, setup.ErrAlreadyCompleted) {
		t.Fatalf("expected ErrAlreadyCompleted, got %v", err)
	}

	state, err := runtime.Store.GetState(context.Background())
	if err != nil {
		t.Fatalf("failed to read setup state: %v", err)
	}
	if !state.SetupCompleted || state.SetupCompletedAt == nil || !completed.CompletedAt.Equal(*state.SetupCompletedAt) {
		t.Fatal("expected setup state to be completed")
	}
	if state.OwnerUserID == nil || *state.OwnerUserID != owner.ID {
		t.Fatalf("expected owner ID %d in setup state, got %v", owner.ID, state.OwnerUserID)
	}
}

func TestCompleteRejectsBlankUsername(t *testing.T) {
	t.Parallel()

	_, err := setup.PrepareOwner(t.Context(), "   ", "password123")
	if !errors.Is(err, account.ErrUsernameRequired) {
		t.Fatalf("expected account.ErrUsernameRequired, got %v", err)
	}
}
