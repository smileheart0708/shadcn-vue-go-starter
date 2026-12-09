package password

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/sync/semaphore"
)

const (
	MinLength               = 8
	passwordSaltBytes       = 16
	passwordHashBytes       = 32
	passwordMemoryBudgetKiB = 76 * 1024
	passwordMaxWaiters      = 32
)

type passwordProfile struct {
	memoryKiB uint32
	passes    uint32
	threads   uint8
}

// The first profile is used for new passwords. Keep every profile this service
// has written: failed logins must do the same work across database versions.
var passwordProfiles = [...]passwordProfile{
	{memoryKiB: 19 * 1024, passes: 2, threads: 1},
	{memoryKiB: 64 * 1024, passes: 3, threads: 2},
}

func (p passwordProfile) prefix() string {
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$", argon2.Version, p.memoryKiB, p.passes, p.threads)
}

var (
	ErrTooShort     = errors.New("password: too short")
	ErrBusy         = errors.New("auth: password hashing queue is full")
	passwordMemory  = semaphore.NewWeighted(passwordMemoryBudgetKiB)
	passwordWaiters = make(chan struct{}, passwordMaxWaiters)
)

func (p passwordProfile) derive(ctx context.Context, password string, salt []byte) ([]byte, error) {
	select {
	case passwordWaiters <- struct{}{}:
	default:
		return nil, ErrBusy
	}
	weight := int64(p.memoryKiB)
	err := passwordMemory.Acquire(ctx, weight)
	<-passwordWaiters
	if err != nil {
		return nil, err
	}
	// IDKey cannot be interrupted. Hold its working memory until it returns,
	// even when the client disconnects; Go may retain the pages until a later GC.
	defer passwordMemory.Release(weight)
	return argon2.IDKey([]byte(password), salt, p.passes, p.memoryKiB, p.threads, passwordHashBytes), nil
}

// TooShort is the single length rule for setting a password; every entry point
// (setup, registration, administrative creation, change-password) must route here.
//
// It counts characters (code points), not bytes: len("密码密") is 9, so a byte-based
// bound accepted a three-character password while the browser refused to submit it
// (HTML `minlength` counts UTF-16 code units) and the "at least 8 characters" copy was
// wrong for every non-ASCII password. An HTML code-unit count is never smaller than a
// code-point count, so the client-side bound can only be looser than this one: a short
// non-ASCII password reaches the server and gets the translated error instead of being
// blocked in the browser with a message the UI cannot localise.
func TooShort(password string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(password)) < MinLength
}

func Hash(ctx context.Context, password string) (string, error) {
	salt := make([]byte, passwordSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generate password salt: %w", err)
	}

	profile := passwordProfiles[0]
	hash, err := profile.derive(ctx, password, salt)
	if err != nil {
		return "", err
	}
	return profile.prefix() + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(hash), nil
}

type passwordHash struct {
	profile passwordProfile
	salt    [passwordSaltBytes]byte
	digest  [passwordHashBytes]byte
}

func parsePasswordHash(encoded string) (passwordHash, error) {
	for _, profile := range passwordProfiles {
		body, ok := strings.CutPrefix(encoded, profile.prefix())
		if !ok {
			continue
		}
		var hash passwordHash
		saltLength := base64.RawStdEncoding.EncodedLen(len(hash.salt))
		digestLength := base64.RawStdEncoding.EncodedLen(len(hash.digest))
		if len(body) != saltLength+1+digestLength || body[saltLength] != '$' {
			return passwordHash{}, errors.New("auth: invalid password hash field lengths")
		}

		saltBytes, saltErr := base64.RawStdEncoding.Decode(hash.salt[:], []byte(body[:saltLength]))
		digestBytes, digestErr := base64.RawStdEncoding.Decode(hash.digest[:], []byte(body[saltLength+1:]))
		if saltErr != nil || digestErr != nil || saltBytes != len(hash.salt) || digestBytes != len(hash.digest) {
			return passwordHash{}, errors.New("auth: invalid base64 in password hash")
		}
		hash.profile = profile
		return hash, nil
	}
	return passwordHash{}, errors.New("auth: unsupported password hash profile")
}

func (h *passwordHash) matchesProfile(ctx context.Context, password string, profile passwordProfile) (bool, error) {
	digest, err := profile.derive(ctx, password, h.salt[:])
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(digest, h.digest[:]) == 1 && profile == h.profile, nil
}

func (h *passwordHash) matchesLogin(ctx context.Context, password string) (bool, error) {
	// Use the same order and memory reservations on every miss, including the
	// zero-value hash for an unknown account. A successful match can return early.
	for _, profile := range passwordProfiles {
		matches, err := h.matchesProfile(ctx, password, profile)
		if matches || err != nil {
			return matches, err
		}
	}
	return false, nil
}

func Verify(ctx context.Context, password string, encodedHash string) (bool, error) {
	hash, err := parsePasswordHash(encodedHash)
	if err != nil {
		return false, err
	}
	return hash.matchesProfile(ctx, password, hash.profile)
}

// Unknown users take the same failed-login hash path as known users.
func VerifyLogin(ctx context.Context, raw, encoded string, found bool) (bool, error) {
	var hash passwordHash
	if found {
		parsed, err := parsePasswordHash(encoded)
		if err != nil {
			return false, err
		}
		hash = parsed
	}
	return hash.matchesLogin(ctx, raw)
}
