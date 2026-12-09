package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/uptrace/bun"
	"main/internal/account"
	"main/internal/auth"
)

func (s *Store) CreateSession(ctx context.Context, session auth.Session) error {
	return insertSession(ctx, s.db, session)
}

func insertSession(ctx context.Context, db bun.IDB, session auth.Session) error {
	if _, insertErr := db.NewInsert().Model(sessionFromDomain(session)).Exec(ctx); insertErr != nil {
		return fmt.Errorf("auth: insert refresh session: %w", insertErr)
	}
	return nil
}

// RegisterUser commits credentials and the first session together. The issuer signs
// for the generated user ID and must perform no database I/O inside this transaction.
func (s *Store) RegisterUser(ctx context.Context, params account.CreateUserParams, issue func(account.User) (auth.Session, error)) error {
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		user, err := s.insertUser(ctx, tx, params)
		if err != nil {
			return err
		}
		session, err := issue(user)
		if err != nil {
			return err
		}
		return insertSession(ctx, tx, session)
	})
}

func (s *Store) GetSession(ctx context.Context, sessionID string) (auth.Session, error) {
	row := new(sessionRow)
	scanErr := s.db.NewSelect().Model(row).Where("id = ?", sessionID).Scan(ctx)
	if errors.Is(scanErr, sql.ErrNoRows) {
		return auth.Session{}, auth.ErrSessionNotFound
	}
	if scanErr != nil {
		return auth.Session{}, fmt.Errorf("auth: get refresh session: %w", scanErr)
	}
	return row.toDomain(), nil
}

// RotateSession only succeeds while the presented hash still matches the stored current
// hash or a previous hash inside its reuse-grace window, and the session is not revoked.
// On success the consumed hash becomes the new previous generation, leaving a short
// window in which a concurrent or retried rotation is accepted instead of read as reuse.
//
// The window is anchored to the rotation that consumed the token: only a match against the
// current hash opens a fresh deadline. A replay of the previous hash keeps the existing
// deadline, so a stolen previous token cannot be replayed indefinitely to keep its own
// grace window alive and dodge reuse detection.
func (s *Store) RotateSession(ctx context.Context, sessionID string, expectedHash string, nextHash string, lastUsedAt time.Time, idleExpiresAt time.Time, reuseGrace time.Duration) (bool, error) {
	result, updateErr := s.db.NewUpdate().
		Model((*sessionRow)(nil)).
		Set("refresh_token_hash = ?", nextHash).
		Set("prev_token_hash = ?", expectedHash).
		Set("prev_token_valid_until = CASE WHEN refresh_token_hash = ? THEN ? ELSE prev_token_valid_until END", expectedHash, unixSeconds(lastUsedAt.Add(reuseGrace))).
		Set("last_used_at = ?", unixSeconds(lastUsedAt)).
		Set("last_rotated_at = ?", unixSeconds(lastUsedAt)).
		Set("idle_expires_at = ?", unixSeconds(idleExpiresAt)).
		Where("id = ?", sessionID).
		Where("revoked_at IS NULL").
		Where("(refresh_token_hash = ? OR (prev_token_hash = ? AND prev_token_valid_until >= ?))", expectedHash, expectedHash, unixSeconds(lastUsedAt)).
		Exec(ctx)
	if updateErr != nil {
		return false, fmt.Errorf("auth: rotate refresh session: %w", updateErr)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("auth: rotate refresh session rows affected: %w", err)
	}
	return rowsAffected > 0, nil
}

func (s *Store) RevokeSession(ctx context.Context, sessionID string, reason string, revokedAt time.Time) error {
	if _, execErr := s.db.NewUpdate().
		Model((*sessionRow)(nil)).
		Set("revoked_at = COALESCE(revoked_at, ?)", unixSeconds(revokedAt)).
		Set("revoke_reason = COALESCE(revoke_reason, ?)", strings.TrimSpace(reason)).
		Where("id = ?", sessionID).
		Exec(ctx); execErr != nil {
		return fmt.Errorf("auth: revoke session: %w", execErr)
	}
	return nil
}

func (s *Store) UpdatePasswordAndRevokeSessions(ctx context.Context, userID int64, passwordHash string, changedAt time.Time) error {
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		credentialResult, credentialErr := tx.NewUpdate().
			Model((*credentialRow)(nil)).
			Set("password_hash = ?", passwordHash).
			Set("password_changed_at = ?", unixSeconds(changedAt)).
			Set("updated_at = ?", unixSeconds(changedAt)).
			Where("user_id = ?", userID).
			Exec(ctx)
		if credentialErr != nil {
			return fmt.Errorf("auth: update password credential: %w", credentialErr)
		}
		credentialAffected, rowsErr := credentialResult.RowsAffected()
		if rowsErr != nil {
			return fmt.Errorf("auth: inspect password credential update: %w", rowsErr)
		}
		if credentialAffected == 0 {
			// The caller just read this user's credential, so zero rows means it vanished
			// mid-flight. Report not-found instead of claiming the password changed.
			return account.ErrUserNotFound
		}
		versionResult, versionErr := tx.NewUpdate().
			Model((*userRow)(nil)).
			Set("security_version = security_version + 1").
			Set("updated_at = ?", unixSeconds(changedAt)).
			Where("id = ?", userID).
			Exec(ctx)
		if versionErr != nil {
			return fmt.Errorf("auth: bump security version: %w", versionErr)
		}
		versionAffected, versionRowsErr := versionResult.RowsAffected()
		if versionRowsErr != nil {
			return fmt.Errorf("auth: inspect security version update: %w", versionRowsErr)
		}
		if versionAffected == 0 {
			return account.ErrUserNotFound
		}
		if revokeErr := revokeActiveSessions(ctx, tx, userID, "password_changed", changedAt); revokeErr != nil {
			return fmt.Errorf("auth: revoke sessions after password change: %w", revokeErr)
		}
		return nil
	})
}
