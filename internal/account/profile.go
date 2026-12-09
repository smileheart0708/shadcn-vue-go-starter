package account

import (
	"context"
	"errors"
	"log/slog"

	"main/internal/authorization"
)

var ErrDeleteForbidden = errors.New("account: self deletion is forbidden")

func (s *Service) ReplaceAvatar(ctx context.Context, userID int64, data []byte) (User, error) {
	name, err := s.avatars.Save(data)
	if err != nil {
		return User{}, err
	}
	user, previous, err := s.repository.SwapAvatar(ctx, userID, name)
	if err != nil {
		// A lost commit acknowledgement can leave the new name in the database.
		// Startup reconciliation can safely remove it if the write rolled back.
		if errors.Is(err, ErrUserNotFound) {
			s.removeAvatar(ctx, userID, &name)
		}
		return User{}, err
	}
	s.removeAvatar(ctx, userID, previous)
	return user, nil
}

func (s *Service) DeleteSelf(ctx context.Context, userID int64, grants authorization.ViewerAuthorization) error {
	if !grants.Allows(authorization.CapabilityAccountDeleteSelf) {
		return ErrDeleteForbidden
	}
	previous, err := s.repository.DeleteUser(ctx, userID)
	if err != nil {
		return err
	}
	s.removeAvatar(ctx, userID, previous)
	return nil
}

// Startup reconciliation retries cleanup after a successful database change.
func (s *Service) removeAvatar(ctx context.Context, userID int64, name *string) {
	if name == nil {
		return
	}
	if err := s.avatars.Remove(*name); err != nil {
		slog.WarnContext(ctx, "failed to remove avatar file", "user_id", userID, "error", err)
	}
}
