package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
)

// Generated independently with argon2-cffi using the profile from existing databases.
const legacyPasswordFixture = "$argon2id$v=19$m=65536,t=3,p=2$AAECAwQFBgcICQoLDA0ODw$okJ2NfSD9QMeL2yPfIzWUAigvpORGjoV6iPphYdXJKw"

func TestVerifyStoredPasswordProfiles(t *testing.T) {
	t.Parallel()

	current, err := HashPassword(t.Context(), "password123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(current, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("unexpected profile in %q", current)
	}
	for _, encoded := range []string{current, legacyPasswordFixture} {
		hash, parseErr := parsePasswordHash(encoded)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		matches, verifyErr := hash.matchesLogin(t.Context(), "password123")
		if verifyErr != nil || !matches {
			t.Fatalf("could not verify stored hash %q: %v", encoded, verifyErr)
		}
	}
}

func TestRejectInvalidStoredPassword(t *testing.T) {
	t.Parallel()

	for _, encoded := range []string{
		strings.Replace(legacyPasswordFixture, "65536", "262144", 1),
		strings.Replace(legacyPasswordFixture, "t=3", "t=99", 1),
		strings.Replace(legacyPasswordFixture, "p=2", "p=0", 1),
		strings.Replace(legacyPasswordFixture, "AAEC", "!!!!", 1),
		legacyPasswordFixture[:len(legacyPasswordFixture)-1],
		legacyPasswordFixture + strings.Repeat("a", 512),
	} {
		if _, err := parsePasswordHash(encoded); err == nil {
			t.Errorf("accepted invalid stored hash %q", encoded)
		}
	}
}

func TestPasswordFailuresShareMemoryBudget(t *testing.T) {
	// Reserve the process-wide budget exclusively for this test. Only the
	// 19 MiB pass can run; every failed verification must then wait for 64 MiB.
	synctest.Test(t, func(t *testing.T) {
		const reserved = passwordMemoryBudgetKiB - 19*1024
		if !passwordMemory.TryAcquire(reserved) {
			t.Fatal("could not reserve test memory")
		}
		defer passwordMemory.Release(reserved)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		results := make(chan error, 3)
		for _, profile := range []passwordProfile{{}, passwordProfiles[0], passwordProfiles[1]} {
			go func() {
				hash := passwordHash{profile: profile}
				_, err := hash.matchesLogin(ctx, "wrong-password")
				results <- err
			}()
		}
		synctest.Wait()
		if got := len(passwordWaiters); got != cap(results) {
			t.Fatalf("%d failed checks waiting for legacy memory, want %d", got, cap(results))
		}
		cancel()
		for range cap(results) {
			if err := <-results; !errors.Is(err, context.Canceled) {
				t.Fatalf("waiting verification returned %v, want cancellation", err)
			}
		}
	})
}

func TestPasswordQueueRejectsOverflow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if !passwordMemory.TryAcquire(passwordMemoryBudgetKiB) {
			t.Fatal("could not reserve test memory")
		}
		defer passwordMemory.Release(passwordMemoryBudgetKiB)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		results := make(chan error, passwordMaxWaiters)
		for range passwordMaxWaiters {
			go func() {
				_, err := HashPassword(ctx, "password123")
				results <- err
			}()
		}
		synctest.Wait()
		if _, err := HashPassword(t.Context(), "password123"); !errors.Is(err, ErrPasswordHashBusy) {
			t.Fatalf("full queue returned %v, want ErrPasswordHashBusy", err)
		}
		cancel()
		for range passwordMaxWaiters {
			if err := <-results; !errors.Is(err, context.Canceled) {
				t.Fatalf("queued hash returned %v, want cancellation", err)
			}
		}
		if got := len(passwordWaiters); got != 0 {
			t.Fatalf("%d queue slots still occupied after cancellation", got)
		}
	})
}
