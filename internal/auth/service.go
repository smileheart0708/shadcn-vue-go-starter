package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"main/internal/account"
	"main/internal/authorization"
	"main/internal/password"
)

const (
	defaultAccessTTL      = 10 * time.Minute
	defaultRefreshIdleTTL = 7 * 24 * time.Hour
	defaultRefreshAbsTTL  = 30 * 24 * time.Hour
	// defaultRefreshReuseGrace is how long a just-rotated refresh token stays acceptable.
	// It absorbs duplicate refreshes (two tabs, a lost response retried, a browser without
	// Web Locks) without weakening reuse detection beyond one generation.
	defaultRefreshReuseGrace = 30 * time.Second
)

var (
	ErrInvalidToken         = errors.New("auth: invalid token")
	ErrInvalidCredentials   = errors.New("auth: invalid credentials")
	ErrAccountDisabled      = errors.New("auth: account disabled")
	ErrInvalidRefreshToken  = errors.New("auth: invalid refresh token")
	ErrRefreshTokenExpired  = errors.New("auth: refresh token expired")
	ErrRefreshTokenRevoked  = errors.New("auth: refresh token revoked")
	ErrTokenReuseDetected   = errors.New("auth: refresh token reuse detected")
	ErrRegistrationDisabled = errors.New("auth: registration is disabled")

	ErrCurrentPasswordInvalid = errors.New("auth: current password invalid")
	ErrSessionNotFound        = errors.New("auth: session not found")
)

// IsSessionInvalidError reports whether err describes a refresh token the client has
// to throw away, as opposed to an infrastructure failure.
//
// Handlers use it to decide between "clear the cookie and answer 401" and "answer 500".
// Folding every failure into 401 (the previous behaviour) discarded the cookie on
// database errors, so any new session error must be added here deliberately.
func IsSessionInvalidError(err error) bool {
	return errors.Is(err, ErrInvalidRefreshToken) ||
		errors.Is(err, ErrTokenReuseDetected) ||
		errors.Is(err, ErrRefreshTokenRevoked) ||
		errors.Is(err, ErrRefreshTokenExpired) ||
		errors.Is(err, ErrAccountDisabled)
}

type Options struct {
	Secret             []byte
	TTL                time.Duration
	RefreshIdleTTL     time.Duration
	RefreshAbsoluteTTL time.Duration

	// RefreshReuseGrace bounds the previous-generation acceptance window; zero uses the
	// default.
	RefreshReuseGrace time.Duration
}

type Service struct {
	secret             []byte
	ttl                time.Duration
	refreshIdleTTL     time.Duration
	refreshAbsoluteTTL time.Duration
	refreshReuseGrace  time.Duration
	repository         Repository
}

type Principal struct {
	UserID          int64
	SessionID       string
	SecurityVersion int64
}

type Actor struct {
	Principal
	Viewer
}

type Viewer struct {
	User          account.User
	Authorization authorization.ViewerAuthorization
}

type SessionResult struct {
	Viewer       Viewer
	AccessToken  string
	ExpiresAt    time.Time
	RefreshToken string
}

type Session struct {
	ID               string
	UserID           int64
	RefreshTokenHash string
	// PrevTokenHash and PrevTokenValidUntil describe the refresh token consumed by the
	// most recent rotation. They stay acceptable until PrevTokenValidUntil so a duplicate
	// refresh does not revoke the session; see Refresh.
	PrevTokenHash       *string
	PrevTokenValidUntil *time.Time
	CreatedAt           time.Time
	LastUsedAt          time.Time
	LastRotatedAt       *time.Time
	ExpiresAt           time.Time
	IdleExpiresAt       time.Time
	RevokedAt           *time.Time
	RevokeReason        *string
	IP                  *string
	UserAgent           *string
}

// Repository is the persistence seam for refresh-token state. Its
// mutation methods own their transaction so token safety is not driver-specific.
type Repository interface {
	GetAuthRecordByID(context.Context, int64) (account.AuthRecord, error)
	GetAuthRecordByIdentifier(context.Context, string) (account.AuthRecord, error)
	GetUserBasicByID(context.Context, int64) (account.User, error)
	GetPolicies(context.Context) (account.Policies, error)
	RegisterUser(ctx context.Context, params account.CreateUserParams, issue func(account.User) (Session, error)) error
	CreateSession(ctx context.Context, session Session) error
	GetSession(ctx context.Context, sessionID string) (Session, error)
	RotateSession(ctx context.Context, sessionID string, expectedHash string, nextHash string, lastUsedAt time.Time, idleExpiresAt time.Time, reuseGrace time.Duration) (bool, error)
	RevokeSession(ctx context.Context, sessionID string, reason string, revokedAt time.Time) error
	UpdatePasswordAndRevokeSessions(ctx context.Context, userID int64, passwordHash string, changedAt time.Time) error
}

func NewService(options Options, repository Repository) *Service {
	if options.TTL <= 0 {
		options.TTL = defaultAccessTTL
	}
	if options.RefreshIdleTTL <= 0 {
		options.RefreshIdleTTL = defaultRefreshIdleTTL
	}
	if options.RefreshAbsoluteTTL <= 0 {
		options.RefreshAbsoluteTTL = defaultRefreshAbsTTL
	}
	if options.RefreshReuseGrace <= 0 {
		options.RefreshReuseGrace = defaultRefreshReuseGrace
	}

	return &Service{
		secret:             options.Secret,
		ttl:                options.TTL,
		refreshIdleTTL:     options.RefreshIdleTTL,
		refreshAbsoluteTTL: options.RefreshAbsoluteTTL,
		refreshReuseGrace:  options.RefreshReuseGrace,
		repository:         repository,
	}
}

// RefreshLifetime includes the effective default used for session expiry.
func (s *Service) RefreshLifetime() time.Duration { return s.refreshAbsoluteTTL }

func (s *Service) Authenticate(ctx context.Context, token string) (Actor, error) {
	principal, err := s.parseAccessToken(token)
	if err != nil {
		return Actor{}, err
	}

	return s.RevalidateActor(ctx, principal)
}

func (s *Service) Login(ctx context.Context, identifier string, rawPassword string, ip string, userAgent string) (SessionResult, error) {
	record, err := s.repository.GetAuthRecordByIdentifier(ctx, strings.TrimSpace(identifier))
	if err != nil && !errors.Is(err, account.ErrUserNotFound) {
		return SessionResult{}, err
	}
	passwordMatches, err := password.VerifyLogin(ctx, rawPassword, record.PasswordHash, err == nil)
	if err != nil {
		return SessionResult{}, fmt.Errorf("auth: verify password: %w", err)
	}
	if !passwordMatches {
		return SessionResult{}, ErrInvalidCredentials
	}
	if record.Status != account.StatusActive {
		return SessionResult{}, ErrAccountDisabled
	}

	return s.issueSessionForUser(ctx, record.User, ip, userAgent)
}

func (s *Service) Register(ctx context.Context, input account.NewUser, ip string, userAgent string) (SessionResult, error) {
	policies, err := s.repository.GetPolicies(ctx)
	if err != nil {
		return SessionResult{}, err
	}
	// A disabled instance answers before the fields are looked at: this is the door, not
	// an input error.
	if !policies.PublicRegistrationEnabled {
		return SessionResult{}, ErrRegistrationDisabled
	}

	params, err := input.Prepare(ctx)
	if err != nil {
		return SessionResult{}, err
	}
	var result SessionResult
	err = s.repository.RegisterUser(ctx, params, func(user account.User) (Session, error) {
		session, issued, issueErr := s.newSession(user, policies.Authorization(user.Role), ip, userAgent)
		result = issued
		return session, issueErr
	})
	if err != nil {
		return SessionResult{}, err
	}
	return result, nil
}

func (s *Service) Refresh(ctx context.Context, rawToken string) (SessionResult, error) {
	sessionID, err := refreshSessionID(rawToken)
	if err != nil {
		return SessionResult{}, ErrInvalidRefreshToken
	}

	session, err := s.repository.GetSession(ctx, sessionID)
	if errors.Is(err, ErrSessionNotFound) {
		return SessionResult{}, ErrInvalidRefreshToken
	}
	if err != nil {
		return SessionResult{}, err
	}

	now := time.Now().UTC()
	switch {
	case session.RevokedAt != nil:
		return SessionResult{}, ErrRefreshTokenRevoked
	case now.After(session.ExpiresAt):
		if revokeErr := s.revokeSessionByID(ctx, session.ID, "refresh_expired"); revokeErr != nil {
			return SessionResult{}, revokeErr
		}
		return SessionResult{}, ErrRefreshTokenExpired
	case now.After(session.IdleExpiresAt):
		if revokeErr := s.revokeSessionByID(ctx, session.ID, "refresh_idle_expired"); revokeErr != nil {
			return SessionResult{}, revokeErr
		}
		return SessionResult{}, ErrRefreshTokenExpired
	}

	expectedHash := hashRefreshToken(rawToken)
	matchesCurrent := constantTimeHashEqual(session.RefreshTokenHash, expectedHash)
	matchesPrevious := session.PrevTokenHash != nil && session.PrevTokenValidUntil != nil &&
		!now.After(*session.PrevTokenValidUntil) && constantTimeHashEqual(*session.PrevTokenHash, expectedHash)
	if !matchesCurrent && !matchesPrevious {
		// Only a previous token whose grace has elapsed is genuine reuse and revokes the
		// session. Any other unknown token answers 401 without revoking: the session id is
		// the access token's sid claim, so a bare id must not let a holder end the session.
		if session.PrevTokenHash != nil && constantTimeHashEqual(*session.PrevTokenHash, expectedHash) {
			if revokeErr := s.revokeSessionByID(ctx, session.ID, "token_reuse_detected"); revokeErr != nil {
				return SessionResult{}, revokeErr
			}
			return SessionResult{}, ErrTokenReuseDetected
		}
		return SessionResult{}, ErrInvalidRefreshToken
	}

	user, err := s.repository.GetUserBasicByID(ctx, session.UserID)
	if errors.Is(err, account.ErrUserNotFound) {
		if revokeErr := s.revokeSessionByID(ctx, session.ID, "user_not_found"); revokeErr != nil {
			return SessionResult{}, revokeErr
		}
		return SessionResult{}, ErrInvalidRefreshToken
	}
	if err != nil {
		return SessionResult{}, err
	}
	if user.Status != account.StatusActive {
		if revokeErr := s.revokeSessionByID(ctx, session.ID, "account_disabled"); revokeErr != nil {
			return SessionResult{}, revokeErr
		}
		return SessionResult{}, ErrAccountDisabled
	}

	// Built before rotation on purpose. rotateSession is the commit point: after it lands the
	// old refresh token survives only as the previous generation inside its grace window, and
	// once that window passes a replay is read as token reuse and revokes the session. A
	// fallible step run after the commit would therefore turn a transient error into a forced
	// logout, so the policy read has to happen first. The only step left after the commit is
	// issuing the access token, which revokes explicitly on failure.
	viewerAuthorization, err := s.buildViewerAuthorization(ctx, user.Role)
	if err != nil {
		return SessionResult{}, err
	}

	nextSecret, err := randomTokenComponent(32)
	if err != nil {
		return SessionResult{}, err
	}
	nextRefreshToken := composeRefreshToken(session.ID, nextSecret)
	nextTokenHash := hashRefreshToken(nextRefreshToken)
	nextIdleExpiresAt := now.Add(s.refreshIdleTTL)

	rotated, err := s.rotateSession(ctx, session.ID, expectedHash, nextTokenHash, now, nextIdleExpiresAt)
	if err != nil {
		return SessionResult{}, err
	}
	if !rotated {
		// A concurrent writer moved the session past this token between our read and the
		// conditional update. That is a lost benign race, not proven reuse, so answer 401
		// without revoking.
		return SessionResult{}, ErrInvalidRefreshToken
	}

	accessToken, expiresAt, err := s.issueAccessToken(user, session.ID)
	if err != nil {
		return SessionResult{}, s.revokeSessionAfterAccessTokenIssueFailure(ctx, session.ID, err)
	}

	return SessionResult{
		Viewer: Viewer{
			User:          user,
			Authorization: viewerAuthorization,
		},
		AccessToken:  accessToken,
		ExpiresAt:    expiresAt,
		RefreshToken: nextRefreshToken,
	}, nil
}

func (s *Service) Logout(ctx context.Context, rawToken string) error {
	sessionID, err := refreshSessionID(rawToken)
	if err != nil {
		return err
	}

	session, err := s.repository.GetSession(ctx, sessionID)
	if errors.Is(err, ErrSessionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}

	expectedHash := hashRefreshToken(rawToken)
	matchesToken := constantTimeHashEqual(session.RefreshTokenHash, expectedHash) ||
		(session.PrevTokenHash != nil && constantTimeHashEqual(*session.PrevTokenHash, expectedHash))
	if !matchesToken {
		// The cookie does not authenticate this session (wrong secret or a bare session
		// id). Do not revoke: only a real token holder may end the session.
		return nil
	}

	return s.revokeSessionByID(ctx, sessionID, "logout")
}

func (s *Service) ChangePassword(ctx context.Context, actor Actor, currentPassword string, newPassword string) error {
	if password.TooShort(newPassword) {
		return password.ErrTooShort
	}

	record, err := s.repository.GetAuthRecordByID(ctx, actor.User.ID)
	if err != nil {
		return err
	}

	passwordMatches, err := password.Verify(ctx, currentPassword, record.PasswordHash)
	if err != nil {
		return fmt.Errorf("auth: verify current password: %w", err)
	}
	if !passwordMatches {
		return ErrCurrentPasswordInvalid
	}

	passwordHash, err := password.Hash(ctx, newPassword)
	if err != nil {
		return err
	}

	if updateErr := s.repository.UpdatePasswordAndRevokeSessions(ctx, actor.User.ID, passwordHash, time.Now().UTC()); updateErr != nil {
		return fmt.Errorf("auth: change password: %w", updateErr)
	}
	return nil
}

func (s *Service) issueSessionForUser(ctx context.Context, user account.User, ip, userAgent string) (SessionResult, error) {
	grants, err := s.buildViewerAuthorization(ctx, user.Role)
	if err != nil {
		return SessionResult{}, err
	}
	session, result, err := s.newSession(user, grants, ip, userAgent)
	if err != nil {
		return SessionResult{}, err
	}
	if createErr := s.repository.CreateSession(ctx, session); createErr != nil {
		return SessionResult{}, fmt.Errorf("auth: create refresh session: %w", createErr)
	}
	return result, nil
}

func (s *Service) newSession(user account.User, grants authorization.ViewerAuthorization, ip, userAgent string) (Session, SessionResult, error) {
	id, err := randomTokenComponent(16)
	if err != nil {
		return Session{}, SessionResult{}, err
	}
	secret, err := randomTokenComponent(32)
	if err != nil {
		return Session{}, SessionResult{}, err
	}
	access, expires, err := s.issueAccessToken(user, id)
	if err != nil {
		return Session{}, SessionResult{}, err
	}
	refresh := composeRefreshToken(id, secret)
	now := time.Now().UTC()
	session := Session{
		ID: id, UserID: user.ID, RefreshTokenHash: hashRefreshToken(refresh),
		CreatedAt: now, LastUsedAt: now,
		ExpiresAt: now.Add(s.refreshAbsoluteTTL), IdleExpiresAt: now.Add(s.refreshIdleTTL),
		IP: stringPointerOrNil(ip), UserAgent: stringPointerOrNil(userAgent),
	}
	return session, SessionResult{
		Viewer:      Viewer{User: user, Authorization: grants},
		AccessToken: access, ExpiresAt: expires, RefreshToken: refresh,
	}, nil
}

// RevalidateActor re-reads the user, session and policies behind principal. It backs
// both Authenticate and the periodic SSE heartbeat: a long-lived connection
// outlives RequireAuth, so logging out, disabling the account or changing its role must
// end the stream without waiting for the access token to expire. Re-reading the session
// (instead of parsing the bearer token again) is deliberate — the token may expire while
// the session is still valid, and killing a legitimate stream every ten minutes is not
// the goal.
func (s *Service) RevalidateActor(ctx context.Context, principal Principal) (Actor, error) {
	user, err := s.repository.GetUserBasicByID(ctx, principal.UserID)
	switch {
	case errors.Is(err, account.ErrUserNotFound):
		return Actor{}, ErrInvalidToken
	case err != nil:
		// Only a genuinely gone user is a bad token. A database outage or a cancelled
		// request must keep its own identity so RequireAuth can answer 500 instead of
		// telling the client to throw away a valid session. Refresh already works this
		// way (IsSessionInvalidError); folding both cases into ErrInvalidToken here was
		// the same bug on the access-token path.
		return Actor{}, err
	}
	if user.SecurityVersion != principal.SecurityVersion || user.Status != account.StatusActive {
		return Actor{}, ErrInvalidToken
	}

	session, err := s.repository.GetSession(ctx, principal.SessionID)
	switch {
	case errors.Is(err, ErrSessionNotFound):
		return Actor{}, ErrInvalidToken
	case err != nil:
		return Actor{}, err
	}

	now := time.Now().UTC()
	switch {
	case session.UserID != principal.UserID:
		return Actor{}, ErrInvalidToken
	case session.RevokedAt != nil:
		return Actor{}, ErrInvalidToken
	case now.After(session.ExpiresAt):
		return Actor{}, ErrInvalidToken
	case now.After(session.IdleExpiresAt):
		return Actor{}, ErrInvalidToken
	}

	viewerAuthorization, err := s.buildViewerAuthorization(ctx, user.Role)
	if err != nil {
		return Actor{}, err
	}

	return Actor{
		Principal:     principal,
		User:          user,
		Authorization: viewerAuthorization,
	}, nil
}

func (s *Service) buildViewerAuthorization(ctx context.Context, role string) (authorization.ViewerAuthorization, error) {
	policies, err := s.repository.GetPolicies(ctx)
	if err != nil {
		return authorization.ViewerAuthorization{}, err
	}

	return policies.Authorization(role), nil
}

func (s *Service) rotateSession(ctx context.Context, sessionID string, expectedHash string, nextHash string, now time.Time, idleExpiresAt time.Time) (bool, error) {
	rotated, err := s.repository.RotateSession(ctx, sessionID, expectedHash, nextHash, now, idleExpiresAt, s.refreshReuseGrace)
	if err != nil {
		return false, fmt.Errorf("auth: rotate refresh session: %w", err)
	}
	return rotated, nil
}

func (s *Service) revokeSessionByID(ctx context.Context, sessionID string, reason string) error {
	if revokeErr := s.repository.RevokeSession(ctx, sessionID, strings.TrimSpace(reason), time.Now().UTC()); revokeErr != nil {
		return fmt.Errorf("auth: revoke session: %w", revokeErr)
	}
	return nil
}

func (s *Service) revokeSessionAfterAccessTokenIssueFailure(ctx context.Context, sessionID string, issueErr error) error {
	if revokeErr := s.revokeSessionByID(ctx, sessionID, "access_token_issue_failed"); revokeErr != nil {
		return errors.Join(issueErr, fmt.Errorf("auth: revoke session after access token issue failure: %w", revokeErr))
	}
	return issueErr
}

func stringPointerOrNil(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return new(value)
}
