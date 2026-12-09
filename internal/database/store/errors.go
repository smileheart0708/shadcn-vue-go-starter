package store

import (
	"fmt"
	"strings"

	"main/internal/account"
)

// accountWriteError maps a failed user write to the domain error the caller can
// branch on. The dialect reports the violated columns as <table>.<column>; what
// each column means for accounts stays here.
func (s *Store) accountWriteError(err error) error {
	if err == nil {
		return nil
	}
	columns, isUniqueViolation := s.dialect.UniqueViolation(err)
	if !isUniqueViolation {
		return fmt.Errorf("account: write failed: %w", err)
	}
	switch {
	case strings.Contains(columns, "username"):
		return account.ErrUsernameTaken
	case strings.Contains(columns, "email"):
		return account.ErrEmailTaken
	case strings.Contains(columns, "role"):
		return account.ErrOwnerAlreadyExists
	default:
		return fmt.Errorf("account: write failed: %w", err)
	}
}
