package setup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"main/internal/account"
	"main/internal/password"
)

var ErrAlreadyCompleted = errors.New("setup: install already completed")

// State mirrors the persisted installation record.
type State struct {
	SetupCompleted   bool
	OwnerUserID      *int64
	SetupCompletedAt *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type InitialOwner struct {
	Username     string
	PasswordHash string
}

type Completion struct {
	OwnerID     int64
	CompletedAt time.Time
}

// PrepareOwner rejects invalid credentials before persisting a database selection.
func PrepareOwner(ctx context.Context, username, raw string) (InitialOwner, error) {
	if err := account.ValidateNewAccount(username, raw); err != nil {
		return InitialOwner{}, err
	}
	hash, err := password.Hash(ctx, raw)
	if err != nil {
		return InitialOwner{}, fmt.Errorf("setup: hash initial password: %w", err)
	}
	return InitialOwner{Username: strings.TrimSpace(username), PasswordHash: hash}, nil
}
