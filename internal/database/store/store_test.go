package store

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uptrace/bun"
	"main/internal/account"
	"main/internal/auth"
	"main/internal/authorization"
	"main/internal/avatar"
	"main/internal/database/dialect"
	"main/internal/database/dialect/postgresql"
	"main/internal/database/dialect/sqlite"
	"main/internal/database/migrate"
)

func TestCreateUserReturnsGeneratedIDAndDomainErrors(t *testing.T) {
	t.Parallel()

	repository := newTestStore(t)
	ctx := context.Background()

	email := "owner@example.test"
	created, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "owner",
		Email:        &email,
		PasswordHash: "hash",
		Role:         authorization.RoleOwner,
	})
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}
	if created.ID <= 0 {
		t.Fatalf("created user ID = %d, want a generated id", created.ID)
	}
	if created.LastActiveAt != nil {
		t.Fatalf("LastActiveAt = %v, want nil before any session", created.LastActiveAt)
	}

	if _, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "owner",
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	}); !errors.Is(err, account.ErrUsernameTaken) {
		t.Fatalf("duplicate username error = %v, want ErrUsernameTaken", err)
	}

	if _, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "someone",
		Email:        &email,
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	}); !errors.Is(err, account.ErrEmailTaken) {
		t.Fatalf("duplicate email error = %v, want ErrEmailTaken", err)
	}

	if _, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "second-owner",
		PasswordHash: "hash",
		Role:         authorization.RoleOwner,
	}); !errors.Is(err, account.ErrOwnerAlreadyExists) {
		t.Fatalf("second owner error = %v, want ErrOwnerAlreadyExists", err)
	}

	record, err := repository.GetAuthRecordByIdentifier(ctx, "OWNER")
	if err != nil {
		t.Fatalf("GetAuthRecordByIdentifier() error = %v", err)
	}
	if record.ID != created.ID || record.PasswordHash != "hash" {
		t.Fatalf("auth record = %+v, want id %d and the stored hash", record, created.ID)
	}
}

// Regression: the identifier shape selects the column. The legacy email-shaped account is
// created first on purpose — the old OR query returned the smallest id matching either
// column, so this order is exactly what made the email's owner resolve to the other
// account. Swapping the creation order makes the test pass on the old query again.
func TestGetAuthRecordByIdentifierSeparatesUsernamesFromEmails(t *testing.T) {
	t.Parallel()

	repository := newTestStore(t)
	ctx := context.Background()

	legacy, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "carol@example.com",
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	})
	if err != nil {
		t.Fatalf("CreateUser(legacy email-shaped username) error = %v", err)
	}

	emailOwner := "carol@example.com"
	created, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "carol",
		Email:        &emailOwner,
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	})
	if err != nil {
		t.Fatalf("CreateUser(email owner) error = %v", err)
	}

	record, err := repository.GetAuthRecordByIdentifier(ctx, "CAROL@EXAMPLE.COM")
	if err != nil {
		t.Fatalf("GetAuthRecordByIdentifier(email) error = %v", err)
	}
	if record.ID != created.ID {
		t.Fatalf("email identifier resolved to user %d, want %d (legacy username owns id %d)", record.ID, created.ID, legacy.ID)
	}

	record, err = repository.GetAuthRecordByIdentifier(ctx, "carol")
	if err != nil {
		t.Fatalf("GetAuthRecordByIdentifier(username) error = %v", err)
	}
	if record.ID != created.ID {
		t.Fatalf("username identifier resolved to user %d, want %d", record.ID, created.ID)
	}
}

func TestListUsersFiltersPagesAndReportsLastActivity(t *testing.T) {
	t.Parallel()

	repository := newTestStore(t)
	ctx := context.Background()

	created := make([]account.User, 0, 3)
	for _, username := range []string{"alice", "bob", "carol"} {
		user, err := repository.CreateUser(ctx, account.CreateUserParams{
			Username:     username,
			PasswordHash: "hash",
			Role:         authorization.RoleUser,
		})
		if err != nil {
			t.Fatalf("CreateUser(%q) error = %v", username, err)
		}
		created = append(created, user)
	}

	lastUsedAt := time.Now().UTC().Add(-time.Minute)
	if err := repository.CreateSession(ctx, auth.Session{
		ID:               "alice-session",
		UserID:           created[0].ID,
		RefreshTokenHash: "hash",
		CreatedAt:        lastUsedAt,
		LastUsedAt:       lastUsedAt,
		ExpiresAt:        lastUsedAt.Add(time.Hour),
		IdleExpiresAt:    lastUsedAt.Add(time.Hour),
	}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	page, err := repository.ListUsers(ctx, account.ListUsersParams{Page: 1, PageSize: 2})
	if err != nil {
		t.Fatalf("ListUsers() error = %v", err)
	}
	if page.Total != 3 || len(page.Items) != 2 {
		t.Fatalf("ListUsers() = total %d, items %d; want total 3, items 2", page.Total, len(page.Items))
	}

	secondPage, err := repository.ListUsers(ctx, account.ListUsersParams{Page: 2, PageSize: 2})
	if err != nil {
		t.Fatalf("ListUsers(page 2) error = %v", err)
	}
	if len(secondPage.Items) != 1 {
		t.Fatalf("second page items = %d, want 1", len(secondPage.Items))
	}

	filtered, err := repository.ListUsers(ctx, account.ListUsersParams{Query: "ALI", Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("ListUsers(query) error = %v", err)
	}
	if filtered.Total != 1 || len(filtered.Items) != 1 || filtered.Items[0].Username != "alice" {
		t.Fatalf("case-insensitive query returned %+v, want only alice", filtered.Items)
	}
	if filtered.Items[0].LastActiveAt == nil {
		t.Fatal("LastActiveAt = nil, want the session activity timestamp")
	}

	// LIKE metacharacters in the search term must match literally, not act as wildcards.
	for _, wildcard := range []string{"%", "_"} {
		matches, err := repository.ListUsers(ctx, account.ListUsersParams{Query: wildcard, Page: 1, PageSize: 10})
		if err != nil {
			t.Fatalf("ListUsers(query %q) error = %v", wildcard, err)
		}
		if matches.Total != 0 {
			t.Fatalf("ListUsers(query %q) matched %d users, want 0", wildcard, matches.Total)
		}
	}

	if _, err := repository.SetUserStatus(ctx, created[1].ID, account.StatusDisabled); err != nil {
		t.Fatalf("SetUserStatus() error = %v", err)
	}
	disabled, err := repository.ListUsers(ctx, account.ListUsersParams{Status: account.StatusDisabled, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("ListUsers(status) error = %v", err)
	}
	if disabled.Total != 1 || disabled.Items[0].Username != "bob" {
		t.Fatalf("status filter returned %+v, want only bob", disabled.Items)
	}
}

func TestRotateSessionEnforcesHashAndReuseGrace(t *testing.T) {
	t.Parallel()

	repository := newTestStore(t)
	ctx := context.Background()

	user, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "rotator",
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	})
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}
	now := time.Now().UTC()
	grace := time.Minute
	if err := repository.CreateSession(ctx, auth.Session{
		ID:               "session",
		UserID:           user.ID,
		RefreshTokenHash: "first-hash",
		CreatedAt:        now,
		LastUsedAt:       now,
		ExpiresAt:        now.Add(time.Hour),
		IdleExpiresAt:    now.Add(time.Hour),
		IP:               new("127.0.0.1"),
		UserAgent:        new("test-agent"),
	}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	rotated, err := repository.RotateSession(ctx, "session", "first-hash", "second-hash", now, now.Add(time.Hour), grace)
	if err != nil || !rotated {
		t.Fatalf("RotateSession() = (%v, %v), want (true, nil)", rotated, err)
	}

	// The consumed token stays acceptable within the grace window, so a duplicate refresh
	// rotates again instead of failing.
	retried, err := repository.RotateSession(ctx, "session", "first-hash", "third-hash", now.Add(time.Second), now.Add(time.Hour), grace)
	if err != nil || !retried {
		t.Fatalf("RotateSession(within grace) = (%v, %v), want (true, nil)", retried, err)
	}

	session, err := repository.GetSession(ctx, "session")
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if session.RefreshTokenHash != "third-hash" {
		t.Fatalf("stored hash = %q, want third-hash", session.RefreshTokenHash)
	}
	if session.IP == nil || *session.IP != "127.0.0.1" || session.UserAgent == nil || *session.UserAgent != "test-agent" {
		t.Fatalf("session metadata = %+v, want the stored client details", session)
	}

	// Once the window elapses the consumed token is rejected.
	stale, err := repository.RotateSession(ctx, "session", "first-hash", "fourth-hash", now.Add(time.Second).Add(grace).Add(time.Second), now.Add(time.Hour), grace)
	if err != nil || stale {
		t.Fatalf("RotateSession(past grace) = (%v, %v), want (false, nil)", stale, err)
	}

	// A token that matches neither the current nor a live previous generation is rejected.
	unknown, err := repository.RotateSession(ctx, "session", "unknown-hash", "fifth-hash", now, now.Add(time.Hour), grace)
	if err != nil || unknown {
		t.Fatalf("RotateSession(unknown) = (%v, %v), want (false, nil)", unknown, err)
	}

	if err := repository.RevokeSession(ctx, "session", "logout", now); err != nil {
		t.Fatalf("RevokeSession() error = %v", err)
	}
	revoked, err := repository.RotateSession(ctx, "session", "third-hash", "sixth-hash", now, now.Add(time.Hour), grace)
	if err != nil || revoked {
		t.Fatalf("RotateSession(revoked) = (%v, %v), want (false, nil)", revoked, err)
	}
}

// A replay inside the grace window must not move the deadline. If it did, a stolen previous
// token could be replayed forever and reuse would never be detected; the window is anchored
// to the real rotation, so a replay past that deadline is rejected.
func TestRotateSessionReplayDoesNotExtendReuseGrace(t *testing.T) {
	t.Parallel()

	repository := newTestStore(t)
	ctx := context.Background()

	user, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "replayer",
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	})
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}
	now := time.Now().UTC()
	grace := time.Minute
	if err := repository.CreateSession(ctx, auth.Session{
		ID:               "session",
		UserID:           user.ID,
		RefreshTokenHash: "first-hash",
		CreatedAt:        now,
		LastUsedAt:       now,
		ExpiresAt:        now.Add(time.Hour),
		IdleExpiresAt:    now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	if rotated, err := repository.RotateSession(ctx, "session", "first-hash", "second-hash", now, now.Add(time.Hour), grace); err != nil || !rotated {
		t.Fatalf("RotateSession() = (%v, %v), want (true, nil)", rotated, err)
	}
	// Replay the consumed token inside the window; it still rotates.
	if replayed, err := repository.RotateSession(ctx, "session", "first-hash", "third-hash", now.Add(50*time.Second), now.Add(time.Hour), grace); err != nil || !replayed {
		t.Fatalf("RotateSession(replay within grace) = (%v, %v), want (true, nil)", replayed, err)
	}
	// The replay must not have pushed the deadline to now+50s+grace; past the original
	// now+grace the consumed token is rejected.
	stale, err := repository.RotateSession(ctx, "session", "first-hash", "fourth-hash", now.Add(grace).Add(time.Second), now.Add(time.Hour), grace)
	if err != nil || stale {
		t.Fatalf("RotateSession(after original grace) = (%v, %v), want (false, nil)", stale, err)
	}
}

func TestGetSessionReportsNotFound(t *testing.T) {
	t.Parallel()

	repository := newTestStore(t)
	if _, err := repository.GetSession(context.Background(), "missing"); !errors.Is(err, auth.ErrSessionNotFound) {
		t.Fatalf("GetSession() error = %v, want ErrSessionNotFound", err)
	}
}

// UpdateProfile serves both the self-service and administrative edit paths, so pin the
// stored fields and the not-found contract the handlers rely on. Atomicity itself is a
// property of the transaction and cannot be asserted deterministically from here.
func TestUpdateProfileWritesFieldsAndReportsMissingUser(t *testing.T) {
	t.Parallel()

	repository := newTestStore(t)
	ctx := context.Background()

	created, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "alice",
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	})
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}

	email := "alice@example.test"
	updated, err := repository.UpdateProfile(ctx, created.ID, "alice-renamed", &email)
	if err != nil {
		t.Fatalf("UpdateProfile() error = %v", err)
	}
	if updated.ID != created.ID || updated.Username != "alice-renamed" {
		t.Fatalf("UpdateProfile() = %+v, want the updated username", updated)
	}
	if updated.Email == nil || *updated.Email != email {
		t.Fatalf("updated email = %v, want %q", updated.Email, email)
	}

	loaded, err := repository.GetUserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetUserByID() error = %v", err)
	}
	if loaded.Username != "alice-renamed" || loaded.Email == nil || *loaded.Email != email {
		t.Fatalf("persisted user = %+v, want the updated fields", loaded)
	}

	if _, err := repository.UpdateProfile(ctx, created.ID+1000, "ghost", nil); !errors.Is(err, account.ErrUserNotFound) {
		t.Fatalf("UpdateProfile(missing) error = %v, want ErrUserNotFound", err)
	}
}

func TestListAvatarPathsTracksUserReferences(t *testing.T) {
	t.Parallel()

	repository := newTestStore(t)
	ctx := context.Background()

	paths, err := repository.ListAvatarPaths(ctx)
	if err != nil {
		t.Fatalf("ListAvatarPaths(empty) error = %v", err)
	}
	if len(paths) != 0 {
		t.Fatalf("ListAvatarPaths(empty) = %v, want no entries", paths)
	}

	created, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "owner",
		PasswordHash: "hash",
		Role:         authorization.RoleOwner,
	})
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}

	// A user without an avatar has NULL, which the query must not turn into a panic.
	paths, err = repository.ListAvatarPaths(ctx)
	if err != nil {
		t.Fatalf("ListAvatarPaths(user without avatar) error = %v", err)
	}
	if len(paths) != 0 {
		t.Fatalf("ListAvatarPaths(user without avatar) = %v, want no entries", paths)
	}

	name := "0123456789abcdef0123456789abcdef.png"
	if _, _, err := repository.SwapAvatar(ctx, created.ID, name); err != nil {
		t.Fatalf("UpdateAvatar() error = %v", err)
	}

	paths, err = repository.ListAvatarPaths(ctx)
	if err != nil {
		t.Fatalf("ListAvatarPaths() error = %v", err)
	}
	if len(paths) != 1 || paths[0] != name {
		t.Fatalf("ListAvatarPaths() = %v, want [%q]", paths, name)
	}

	if _, err := repository.DeleteUser(ctx, created.ID); err != nil {
		t.Fatalf("DeleteUser() error = %v", err)
	}
	paths, err = repository.ListAvatarPaths(ctx)
	if err != nil {
		t.Fatalf("ListAvatarPaths(after delete) error = %v", err)
	}
	if len(paths) != 0 {
		t.Fatalf("ListAvatarPaths(after delete) = %v, want no entries", paths)
	}
}

// The authentication path re-reads the user on every request through GetUserBasicByID,
// which must not pay for the LastActiveAt subquery that ListUsers needs. Pin the
// difference: the full read reports activity, the basic read leaves it nil.
func TestGetUserBasicByIDOmitsLastActivity(t *testing.T) {
	t.Parallel()

	repository := newTestStore(t)
	ctx := context.Background()

	created, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "alice",
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	})
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}
	lastUsedAt := time.Now().UTC().Add(-time.Minute)
	if err := repository.CreateSession(ctx, auth.Session{
		ID:               "alice-session",
		UserID:           created.ID,
		RefreshTokenHash: "hash",
		CreatedAt:        lastUsedAt,
		LastUsedAt:       lastUsedAt,
		ExpiresAt:        lastUsedAt.Add(time.Hour),
		IdleExpiresAt:    lastUsedAt.Add(time.Hour),
	}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	full, err := repository.GetUserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetUserByID() error = %v", err)
	}
	if full.LastActiveAt == nil {
		t.Fatal("GetUserByID().LastActiveAt = nil, want the session activity timestamp")
	}

	basic, err := repository.GetUserBasicByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetUserBasicByID() error = %v", err)
	}
	if basic.LastActiveAt != nil {
		t.Fatalf("GetUserBasicByID().LastActiveAt = %v, want nil", basic.LastActiveAt)
	}
	if basic.ID != created.ID || basic.Username != created.Username || basic.Role != created.Role || basic.Status != created.Status {
		t.Fatalf("GetUserBasicByID() = %+v, want the user's own fields", basic)
	}
	if _, err := repository.GetUserBasicByID(ctx, created.ID+1000); !errors.Is(err, account.ErrUserNotFound) {
		t.Fatalf("GetUserBasicByID(missing) error = %v, want ErrUserNotFound", err)
	}
}

// A password change must not report success when the credential row is gone. Deleting it
// underneath the update is the only way to exercise the RowsAffected guard, and the
// rollback must leave security_version untouched.
func TestUpdatePasswordAndRevokeSessionsReportsMissingCredential(t *testing.T) {
	t.Parallel()

	repository := newTestStore(t)
	ctx := context.Background()

	created, err := repository.CreateUser(ctx, account.CreateUserParams{
		Username:     "alice",
		PasswordHash: "hash",
		Role:         authorization.RoleUser,
	})
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}

	if _, err := repository.db.NewDelete().Model((*credentialRow)(nil)).Where("user_id = ?", created.ID).Exec(ctx); err != nil {
		t.Fatalf("delete credential: %v", err)
	}

	err = repository.UpdatePasswordAndRevokeSessions(ctx, created.ID, "new-hash", time.Now().UTC())
	if !errors.Is(err, account.ErrUserNotFound) {
		t.Fatalf("UpdatePasswordAndRevokeSessions() error = %v, want ErrUserNotFound", err)
	}

	user, err := repository.GetUserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetUserByID() error = %v", err)
	}
	if user.SecurityVersion != 1 {
		t.Fatalf("security_version = %d, want 1 (the bump must roll back)", user.SecurityVersion)
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()

	var driver dialect.Driver = sqlite.New()
	dsn := filepath.Join(t.TempDir(), "app.db")
	if server := os.Getenv("TEST_POSTGRES_URL"); server != "" {
		driver = postgresql.New()
		dsn = isolatedPostgresURL(t, server)
	}
	sqldb, err := driver.Open(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	db := bun.NewDB(sqldb, driver.BunDialect())
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Fatalf("close database: %v", closeErr)
		}
	})
	if migrateErr := migrate.Run(context.Background(), db, driver.Migrations()); migrateErr != nil {
		t.Fatalf("apply migrations: %v", migrateErr)
	}
	return New(db, driver)
}

// A separate schema per test lets the same storage contracts run concurrently on PostgreSQL.
func isolatedPostgresURL(t *testing.T, server string) string {
	t.Helper()
	d := postgresql.New()
	conn, err := d.Open(t.Context(), server)
	if err != nil {
		t.Fatal(err)
	}
	admin := bun.NewDB(conn, d.BunDialect())
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Error(err)
		}
	})
	schema := "starter_test_" + strings.ToLower(rand.Text())
	if _, err := admin.ExecContext(t.Context(), "CREATE SCHEMA ?", bun.Ident(schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP SCHEMA ? CASCADE", bun.Ident(schema)); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal("invalid TEST_POSTGRES_URL")
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

func TestRegistrationRollsBackAndCanRetry(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	ctx := t.Context()
	input := account.CreateUserParams{Username: "member", Role: authorization.RoleUser, PasswordHash: "hash"}
	issueErr := errors.New("signing failed")
	if err := store.RegisterUser(ctx, input, func(account.User) (auth.Session, error) { return auth.Session{}, issueErr }); !errors.Is(err, issueErr) {
		t.Fatalf("signing failure = %v", err)
	}
	issue := func(user account.User) (auth.Session, error) {
		now := time.Now().UTC()
		return auth.Session{ID: "session", UserID: user.ID, RefreshTokenHash: "hash", CreatedAt: now, LastUsedAt: now, ExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(time.Hour)}, nil
	}
	if err := store.RegisterUser(ctx, input, func(user account.User) (auth.Session, error) {
		session, err := issue(user)
		session.UserID = -1 // Force the session INSERT to fail after credentials have been written.
		return session, err
	}); err == nil {
		t.Fatal("expected session foreign key violation")
	}
	for _, model := range []any{(*userRow)(nil), (*credentialRow)(nil), (*sessionRow)(nil)} {
		count, err := store.db.NewSelect().Model(model).Count(ctx)
		if err != nil || count != 0 {
			t.Fatalf("after rollback %T count = %d, err = %v", model, count, err)
		}
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() { results <- store.RegisterUser(ctx, input, issue) })
	}
	wg.Wait()
	close(results)
	var committed, duplicates int
	for err := range results {
		switch {
		case err == nil:
			committed++
		case errors.Is(err, account.ErrUsernameTaken):
			duplicates++
		default:
			t.Fatal(err)
		}
	}
	if committed != 1 || duplicates != 1 {
		t.Fatalf("commits = %d, duplicates = %d", committed, duplicates)
	}
	session, err := store.GetSession(ctx, "session")
	if err != nil {
		t.Fatal(err)
	}
	record, err := store.GetAuthRecordByIdentifier(ctx, "member")
	if err != nil || record.ID != session.UserID || record.PasswordHash != "hash" {
		t.Fatalf("registered account and session disagree: user %d, session user %d, err %v", record.ID, session.UserID, err)
	}
}

func TestConcurrentAvatarReplacementsCleanSupersededFiles(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := newTestStore(t)
	dir := t.TempDir()
	accounts := account.NewService(store, avatar.New(dir))
	user, err := store.CreateUser(ctx, account.CreateUserParams{Username: "alice", Role: authorization.RoleUser, PasswordHash: "hash"})
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 5 {
		group.Go(func() {
			if _, replaceErr := accounts.ReplaceAvatar(ctx, user.ID, []byte("\x89PNG\r\n\x1a\n")); replaceErr != nil {
				t.Error(replaceErr)
			}
		})
	}
	group.Wait()
	current, err := store.GetUserBasicByID(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Join(dir, "avatars"))
	if err != nil || len(files) != 1 || current.AvatarPath == nil || files[0].Name() != *current.AvatarPath {
		t.Fatalf("replacement left files %v, path %v, error %v", files, current.AvatarPath, err)
	}
}

func TestConcurrentDisableOnlyRevokesOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := newTestStore(t)
	user, err := store.CreateUser(ctx, account.CreateUserParams{Username: "member", Role: authorization.RoleUser, PasswordHash: "hash"})
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 3 {
		group.Go(func() {
			if _, err := store.SetUserStatus(ctx, user.ID, account.StatusDisabled); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	current, err := store.GetUserBasicByID(ctx, user.ID)
	if err != nil || current.SecurityVersion != user.SecurityVersion+1 {
		t.Fatalf("security version = %d, err = %v", current.SecurityVersion, err)
	}
}
