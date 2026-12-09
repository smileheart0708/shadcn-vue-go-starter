package account

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"main/internal/authorization"
	"main/internal/avatar"
	"main/internal/password"
)

// Account status controls sign-in and the management actions offered for a user.
const (
	StatusActive   = "active"
	StatusDisabled = "disabled"
)

// statusOrder is the authoritative list of every status the API carries, in the order
// the generated frontend enum follows.
//
// It is read by normalizeStatus as well as by the contract generator, so one entry makes a
// status acceptable to the service and visible to the frontend at once. Go cannot reflect
// constants, so the const block above and this list still have to be edited together — a
// constant that never reaches this list fails closed (the service rejects the value)
// instead of being accepted and then dropped downstream.
var statusOrder = []string{
	StatusActive,
	StatusDisabled,
}

// Statuses returns every declared status in declaration order.
//
// Exported for the frontend contract generator; no production code calls it.
func Statuses() []string {
	return slices.Clone(statusOrder)
}

var (
	ErrUserNotFound       = errors.New("account: user not found")
	ErrUsernameTaken      = errors.New("account: username already exists")
	ErrEmailTaken         = errors.New("account: email already exists")
	ErrOwnerAlreadyExists = errors.New("account: owner already exists")

	// These validation errors stay exported so handlers answer a specific code instead
	// of an opaque 500.
	ErrUsernameRequired = errors.New("account: username is required")
	ErrUsernameInvalid  = errors.New("account: username must be 1-32 ASCII letters, digits, dot, underscore or hyphen, starting and ending with a letter or digit")
	ErrEmailInvalid     = errors.New("account: email is invalid")
)

// emailPattern is the Go port of zod's z.email() regex, which the frontend uses on
// form input. The backend is the write boundary, so accepting a value the client
// rejects (or the reverse) would recreate the unparsable-response bug this closes.
// Keep the two patterns in sync when upgrading zod.
var emailPattern = regexp.MustCompile(`^([A-Za-z0-9_'+-]+\.)*[A-Za-z0-9_'+-]*[A-Za-z0-9_+-]@([A-Za-z0-9][A-Za-z0-9-]*\.)+[A-Za-z]{2,}$`)

// usernamePattern is deliberately ASCII-only: usernames identify accounts in login and
// admin surfaces, so Unicode homoglyphs, bidi controls and zero-width characters are not
// worth the impersonation risk. A future display name can carry the localized copy.
// The length bounds are 1-32 and the first/last characters must be alphanumeric so a
// username cannot begin or end with a separator.
var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,30}[A-Za-z0-9])?$`)

type User struct {
	ID              int64
	Username        string
	Email           *string
	AvatarPath      *string
	Status          string
	Role            string
	SecurityVersion int64
	LastActiveAt    *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type AuthRecord struct {
	User
	PasswordHash      string
	PasswordChangedAt *time.Time
}

type CreateUserParams struct {
	Username     string
	Email        *string
	PasswordHash string
	Role         string
}

type UpdateManagedUserParams struct {
	Username string
	Email    *string
}

type ListUsersParams struct {
	Query    string
	Status   string
	Page     int
	PageSize int
}

type ListUsersResult struct {
	Items    []User
	Page     int
	PageSize int
	Total    int
}

// Repository is the persistence seam for account data. Implementations own
// SQL dialects, constraint decoding, and transactions required by each method.
type Repository interface {
	GetPolicies(context.Context) (Policies, error)
	UpdatePolicies(context.Context, PolicyUpdate) (Policies, error)
	CreateUser(ctx context.Context, params CreateUserParams) (User, error)
	// GetUserBasicByID reads the user without LastActiveAt. The authentication hot path
	// re-reads the user on every request but never reads that field, so it must be able
	// to skip the correlated activity subquery GetUserByID carries for ListUsers.
	GetUserBasicByID(ctx context.Context, userID int64) (User, error)
	UpdateProfile(ctx context.Context, userID int64, username string, email *string) (User, error)
	SwapAvatar(ctx context.Context, userID int64, name string) (User, *string, error)
	SetUserStatus(ctx context.Context, userID int64, status string) (User, error)
	DeleteUser(ctx context.Context, userID int64) (*string, error)
	ListUsers(ctx context.Context, params ListUsersParams) (ListUsersResult, error)
}

type Service struct {
	repository Repository
	avatars    *avatar.Store
}

func NewService(repository Repository, avatars *avatar.Store) *Service {
	return &Service{repository: repository, avatars: avatars}
}

func (s *Service) UpdateProfile(ctx context.Context, userID int64, username string, email *string) (User, error) {
	if err := ValidateUsername(username); err != nil {
		return User{}, err
	}

	normalizedEmail, err := normalizeEmailPointer(email)
	if err != nil {
		return User{}, err
	}

	return s.repository.UpdateProfile(ctx, userID, normalizeUsername(username), normalizedEmail)
}

func normalizeListParams(params ListUsersParams) ListUsersParams {
	params.Query = strings.TrimSpace(params.Query)
	params.Status = normalizeStatus(params.Status)
	if params.Page <= 0 {
		params.Page = 1
	}
	if params.PageSize <= 0 {
		params.PageSize = 20
	}
	if params.PageSize > 100 {
		params.PageSize = 100
	}
	return params
}

// normalizeStatus returns the canonical spelling of status, or "" when statusOrder does
// not declare it.
//
// It scans the catalog instead of repeating a switch: the accepted set and the generated
// frontend enum then have exactly one source, which is the same shape as authorization.RoleRank reading
// roleOrder. "" is what the repository reads as "no filter", so an unrecognised filter is
// dropped rather than matched.
func normalizeStatus(status string) string {
	trimmed := strings.TrimSpace(status)
	for _, candidate := range statusOrder {
		if candidate == trimmed {
			return candidate
		}
	}

	return ""
}

// ValidateUsername owns the shape rule every account write shares. The ASCII-only
// charset keeps usernames unambiguous in login and admin surfaces, and no '@' means
// a username can never collide with another account's email. Keeping the rule here
// means setup, registration, administrative creation and profile edits cannot drift.
func ValidateUsername(username string) error {
	normalized := normalizeUsername(username)
	if normalized == "" {
		return ErrUsernameRequired
	}
	if !usernamePattern.MatchString(normalized) {
		return ErrUsernameInvalid
	}
	return nil
}

func normalizeUsername(value string) string {
	return strings.TrimSpace(value)
}

func normalizeEmailPointer(email *string) (*string, error) {
	if email == nil {
		return nil, nil
	}

	normalized := strings.ToLower(strings.TrimSpace(*email))
	if normalized == "" {
		return nil, nil
	}
	if !emailPattern.MatchString(normalized) {
		return nil, ErrEmailInvalid
	}
	return &normalized, nil
}

// ValidateNewAccount checks the username/password pair of every entry point that
// creates an account (setup, registration, administrative creation).
//
// The order is the contract, not an implementation detail: hashing is deliberately
// expensive, so an invalid username must be rejected *before* HashPassword runs, and
// it must win over a short password so all entry points answer the same error code
// when both fields are invalid. Handler-level pre-checks used to enforce this; keeping
// it here means the rule survives a new caller that forgets to validate.
func ValidateNewAccount(username string, raw string) error {
	if err := ValidateUsername(username); err != nil {
		return err
	}
	if password.TooShort(raw) {
		return password.ErrTooShort
	}

	return nil
}

type NewUser struct {
	Username string
	Email    *string
	Password string
}

func (input NewUser) Prepare(ctx context.Context) (CreateUserParams, error) {
	if err := ValidateNewAccount(input.Username, input.Password); err != nil {
		return CreateUserParams{}, err
	}
	email, err := normalizeEmailPointer(input.Email)
	if err != nil {
		return CreateUserParams{}, err
	}
	hash, err := password.Hash(ctx, input.Password)
	if err != nil {
		return CreateUserParams{}, err
	}
	return CreateUserParams{Username: normalizeUsername(input.Username), Email: email, PasswordHash: hash, Role: authorization.RoleUser}, nil
}
