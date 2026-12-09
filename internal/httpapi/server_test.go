package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"main/internal/accountpolicies"
	"main/internal/auth"
	"main/internal/authorization"
	"main/internal/avatar"
	"main/internal/database"
	"main/internal/identity"
	"main/internal/installation"
	"main/internal/logging"
	"main/internal/setup"
)

type testContext struct {
	handler         http.Handler
	authService     *auth.Service
	identityService *identity.Service
	policiesService *accountpolicies.Service
	setupService    *setup.Service
	logStream       *logging.Stream
	dataDir         string
}

type testSuccessEnvelope[T any] struct {
	Success bool `json:"success"`
	Data    T    `json:"data"`
}

type testErrorEnvelope struct {
	Success bool `json:"success"`
	Error   struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func TestInstallSetupOnlyRunsOnceAndCreatesOwnerSession(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)

	stateReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/install/state", nil)
	stateRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(stateRec, stateReq)

	if stateRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, stateRec.Code)
	}

	var stateEnvelope testSuccessEnvelope[installStateResponse]
	decodeJSONResponse(t, stateRec.Body.Bytes(), &stateEnvelope)
	if stateEnvelope.Data.Phase != string(installation.PhaseDatabaseRequired) {
		t.Fatalf("expected fresh install phase %q, got %q", installation.PhaseDatabaseRequired, stateEnvelope.Data.Phase)
	}

	session, refreshCookie := performSetup(t, ctx)
	if refreshCookie == nil {
		t.Fatal("expected refresh cookie after setup")
	}
	if session.Viewer.Authorization.Role != identity.RoleOwner {
		t.Fatalf("expected owner role after setup, got %+v", session.Viewer.Authorization.Role)
	}

	secondReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/install/setup", strings.NewReader(`{"username":"other","password":"password123"}`))
	secondReq.Header.Set("Content-Type", "application/json")
	secondRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(secondRec, secondReq)

	if secondRec.Code != http.StatusConflict {
		t.Fatalf("expected status %d, got %d: %s", http.StatusConflict, secondRec.Code, secondRec.Body.String())
	}

	decodeErrorCode(t, secondRec.Body.Bytes(), string(CodeSetupCompleted))
}

func TestSetupRequiredBlocksNormalAuthRoutesUntilInitialized(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/login", strings.NewReader(`{"identifier":"owner","password":"password123"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected status %d, got %d", http.StatusServiceUnavailable, rec.Code)
	}
	decodeErrorCode(t, rec.Body.Bytes(), string(CodeSetupRequired))
}

// TestUnmatchedAPIPathHonorsSetupBoundary locks the routing contract chi now owns:
// before setup every unknown /api path answers setup_required, after setup it is a
// plain 404. Without this the bootstrap NotFound handler could silently regress.
func TestUnmatchedAPIPathHonorsSetupBoundary(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)

	preReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/does-not-exist", nil)
	preRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(preRec, preReq)
	if preRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("uninitialized install: expected status %d, got %d: %s", http.StatusServiceUnavailable, preRec.Code, preRec.Body.String())
	}
	decodeErrorCode(t, preRec.Body.Bytes(), string(CodeSetupRequired))

	performSetup(t, ctx)

	postReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/does-not-exist", nil)
	postRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusNotFound {
		t.Fatalf("installed: expected status %d, got %d: %s", http.StatusNotFound, postRec.Code, postRec.Body.String())
	}
}

func TestOwnerCanCreateManagedUserByDefault(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)

	rec := createManagedUser(t, ctx, ownerSession.AccessToken, memberCreatePayload)
	if rec.Role != identity.RoleUser {
		t.Fatalf("expected created user role %q, got %q", identity.RoleUser, rec.Role)
	}
}

func TestEmailFormatIsValidatedOnEveryWriteBoundary(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)

	profileReq := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/account/profile",
		strings.NewReader(`{"username":"owner","email":"a@b"}`))
	profileReq.Header.Set("Content-Type", "application/json")
	profileReq.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
	profileRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(profileRec, profileReq)
	if profileRec.Code != http.StatusBadRequest {
		t.Fatalf("profile status = %d, want %d: %s", profileRec.Code, http.StatusBadRequest, profileRec.Body.String())
	}
	decodeErrorCode(t, profileRec.Body.Bytes(), string(CodeEmailInvalid))

	managedReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/management/users",
		strings.NewReader(`{"username":"member","email":"a@b","password":"member1234"}`))
	managedReq.Header.Set("Content-Type", "application/json")
	managedReq.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
	managedRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(managedRec, managedReq)
	if managedRec.Code != http.StatusBadRequest {
		t.Fatalf("managed create status = %d, want %d: %s", managedRec.Code, http.StatusBadRequest, managedRec.Body.String())
	}
	decodeErrorCode(t, managedRec.Body.Bytes(), string(CodeEmailInvalid))

	updateSystemSettings(t, ctx, ownerSession.AccessToken, `{"publicRegistrationEnabled":true}`)
	registerReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/register",
		strings.NewReader(`{"username":"newcomer","email":"a@b","password":"newcomer1234"}`))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(registerRec, registerReq)
	if registerRec.Code != http.StatusBadRequest {
		t.Fatalf("register status = %d, want %d: %s", registerRec.Code, http.StatusBadRequest, registerRec.Body.String())
	}
	decodeErrorCode(t, registerRec.Body.Bytes(), string(CodeEmailInvalid))
}

func TestEmailShapedUsernameIsRejectedAndEmailLoginStillWorks(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)

	profileReq := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/account/profile",
		strings.NewReader(`{"username":"owner","email":"owner@example.com"}`))
	profileReq.Header.Set("Content-Type", "application/json")
	profileReq.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
	profileRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(profileRec, profileReq)
	if profileRec.Code != http.StatusOK {
		t.Fatalf("profile status = %d, want %d: %s", profileRec.Code, http.StatusOK, profileRec.Body.String())
	}

	managedReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/management/users",
		strings.NewReader(`{"username":"owner@example.com","password":"member1234"}`))
	managedReq.Header.Set("Content-Type", "application/json")
	managedReq.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
	managedRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(managedRec, managedReq)
	if managedRec.Code != http.StatusBadRequest {
		t.Fatalf("managed create status = %d, want %d: %s", managedRec.Code, http.StatusBadRequest, managedRec.Body.String())
	}
	decodeErrorCode(t, managedRec.Body.Bytes(), string(CodeUsernameInvalid))

	loginReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/login",
		strings.NewReader(`{"identifier":"owner@example.com","password":"owner1234"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("email login status = %d, want %d: %s", loginRec.Code, http.StatusOK, loginRec.Body.String())
	}
	var loginEnvelope testSuccessEnvelope[sessionResponse]
	decodeJSONResponse(t, loginRec.Body.Bytes(), &loginEnvelope)
	if loginEnvelope.Data.Viewer.Identity.Username != "owner" {
		t.Fatalf("email login resolved to username %q, want owner", loginEnvelope.Data.Viewer.Identity.Username)
	}
}

func TestUsernamePolicyRejectsNonASCIIAndInvalidSeparators(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)

	// The full rule matrix belongs to identity.TestValidateUsername; this covers the
	// HTTP mapping and the JSON transport of non-ASCII/control characters. Do not copy
	// every case here again.
	invalidUsernames := []string{
		"中文",
		"ali\nce",
		"alice bob",
	}
	for _, username := range invalidUsernames {
		payload, err := json.Marshal(map[string]string{
			"username": username,
			"password": "member1234",
		})
		if err != nil {
			t.Fatalf("marshal username %q: %v", username, err)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/management/users", strings.NewReader(string(payload)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
		rec := httptest.NewRecorder()
		ctx.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("username %q status = %d, want %d: %s", username, rec.Code, http.StatusBadRequest, rec.Body.String())
		}
		decodeErrorCode(t, rec.Body.Bytes(), string(CodeUsernameInvalid))
	}

	created := createManagedUser(t, ctx, ownerSession.AccessToken, `{"username":"a.b_c-d","password":"member1234"}`)
	if created.Username != "a.b_c-d" {
		t.Fatalf("created username = %q, want a.b_c-d", created.Username)
	}
}

func TestDefaultPoliciesClosePublicRegistrationAndSelfDeletion(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)

	settingsReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/system/settings", nil)
	settingsReq.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
	settingsRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(settingsRec, settingsReq)
	if settingsRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, settingsRec.Code, settingsRec.Body.String())
	}

	var settingsEnvelope testSuccessEnvelope[accountPoliciesResponse]
	decodeJSONResponse(t, settingsRec.Body.Bytes(), &settingsEnvelope)
	if settingsEnvelope.Data.PublicRegistrationEnabled || settingsEnvelope.Data.SelfServiceAccountDeletionEnabled {
		t.Fatalf("expected both policies disabled by default, got %+v", settingsEnvelope.Data)
	}
	publicConfigReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/auth/public-config", nil)
	publicConfigRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(publicConfigRec, publicConfigReq)
	if publicConfigRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, publicConfigRec.Code)
	}
	if !strings.Contains(publicConfigRec.Body.String(), `"registrationEnabled":false`) {
		t.Fatalf("expected public registration to be disabled, got %s", publicConfigRec.Body.String())
	}

	registerReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/register", strings.NewReader(memberRegisterPayload))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(registerRec, registerReq)
	if registerRec.Code != http.StatusForbidden {
		t.Fatalf("expected status %d, got %d: %s", http.StatusForbidden, registerRec.Code, registerRec.Body.String())
	}
	decodeErrorCode(t, registerRec.Body.Bytes(), string(CodeRegistrationDisabled))
}

func TestPublicRegistrationToggleControlsRegisterRefreshReplayAndLogoutFlow(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)
	updateSystemSettings(t, ctx, ownerSession.AccessToken, `{"publicRegistrationEnabled":true}`)

	_, memberCookie := registerUser(t, ctx)
	if memberCookie == nil {
		t.Fatal("expected refresh cookie for registered member")
	}

	refreshReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/refresh", nil)
	refreshReq.AddCookie(memberCookie)
	refreshRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(refreshRec, refreshReq)

	if refreshRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, refreshRec.Code, refreshRec.Body.String())
	}
	var refreshedEnvelope testSuccessEnvelope[sessionResponse]
	decodeJSONResponse(t, refreshRec.Body.Bytes(), &refreshedEnvelope)
	if refreshedEnvelope.Data.Viewer.Authorization.Role != identity.RoleUser {
		t.Fatalf("expected user role after registration, got %+v", refreshedEnvelope.Data.Viewer.Authorization.Role)
	}
	nextCookie := findCookie(refreshRec.Result().Cookies(), ctx.authServiceCookieName())
	if nextCookie == nil || nextCookie.Value == memberCookie.Value {
		t.Fatal("expected rotated refresh cookie")
	}

	// Within the reuse-grace window a replayed previous token is a benign duplicate refresh
	// (two tabs, a retried request whose response was lost), not reuse, so it must not log
	// the user out.
	replayReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/refresh", nil)
	replayReq.AddCookie(memberCookie)
	replayRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusOK {
		t.Fatalf("expected status %d for in-grace replay, got %d: %s", http.StatusOK, replayRec.Code, replayRec.Body.String())
	}
	if findCookie(replayRec.Result().Cookies(), ctx.authServiceCookieName()) == nil {
		t.Fatal("expected a rotated refresh cookie on in-grace replay")
	}

	latestSessionCookie := loginUser(t, ctx)
	logoutReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/logout", nil)
	logoutReq.AddCookie(latestSessionCookie)
	logoutRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, logoutRec.Code)
	}

	postLogoutRefreshReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/refresh", nil)
	postLogoutRefreshReq.AddCookie(latestSessionCookie)
	postLogoutRefreshRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(postLogoutRefreshRec, postLogoutRefreshReq)
	if postLogoutRefreshRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected status %d, got %d", http.StatusUnauthorized, postLogoutRefreshRec.Code)
	}
}

func TestLogoutIgnoresInvalidRefreshTokenCookie(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	performSetup(t, ctx)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: ctx.authServiceCookieName(), Value: "not-a-refresh-token"}) //nolint:gosec // 请求侧伪造 cookie，Secure/HttpOnly/SameSite 只约束响应里的 Set-Cookie
	rec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}
}

// The refresh handler verifies the token's secret, so a cookie carrying a real session id
// but the wrong secret must not be able to end the session (the id is the access token's
// sid claim).
func TestLogoutRequiresMatchingRefreshSecret(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	_, validCookie := performSetup(t, ctx)
	if validCookie == nil {
		t.Fatal("expected refresh cookie after setup")
	}
	sessionID, _, found := strings.Cut(validCookie.Value, ".")
	if !found || sessionID == "" {
		t.Fatalf("unexpected refresh token shape %q", validCookie.Value)
	}

	forged := &http.Cookie{Name: ctx.authServiceCookieName(), Value: sessionID + ".wrong-secret"} //nolint:gosec // 请求侧伪造 cookie，Secure/HttpOnly/SameSite 只约束响应里的 Set-Cookie
	forgedReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/logout", nil)
	forgedReq.AddCookie(forged)
	forgedRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(forgedRec, forgedReq)
	if forgedRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, forgedRec.Code)
	}

	refreshReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/refresh", nil)
	refreshReq.AddCookie(validCookie)
	refreshRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(refreshRec, refreshReq)
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("expected status %d after forged logout, got %d: %s", http.StatusOK, refreshRec.Code, refreshRec.Body.String())
	}
}

func TestSelfServiceDeletionToggleControlsDeleteFlow(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, ownerCookie := performSetup(t, ctx)
	updateSystemSettings(t, ctx, ownerSession.AccessToken, `{"publicRegistrationEnabled":true}`)

	memberSession, memberCookie := registerUser(t, ctx)

	deleteReq := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/account", nil)
	deleteReq.Header.Set("Authorization", "Bearer "+memberSession.AccessToken)
	deleteReq.AddCookie(memberCookie)
	deleteRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(deleteRec, deleteReq)
	if deleteRec.Code != http.StatusForbidden {
		t.Fatalf("expected status %d, got %d", http.StatusForbidden, deleteRec.Code)
	}
	decodeErrorCode(t, deleteRec.Body.Bytes(), string(CodeAccountDeleteForbidden))

	updateSystemSettings(t, ctx, ownerSession.AccessToken, `{"selfServiceAccountDeletionEnabled":true}`)

	ownerDeleteReq := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/account", nil)
	ownerDeleteReq.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
	ownerDeleteReq.AddCookie(ownerCookie)
	ownerDeleteRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(ownerDeleteRec, ownerDeleteReq)
	if ownerDeleteRec.Code != http.StatusForbidden {
		t.Fatalf("expected status %d, got %d", http.StatusForbidden, ownerDeleteRec.Code)
	}

	memberDeleteReq := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/account", nil)
	memberDeleteReq.Header.Set("Authorization", "Bearer "+memberSession.AccessToken)
	memberDeleteReq.AddCookie(memberCookie)
	memberDeleteRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(memberDeleteRec, memberDeleteReq)
	if memberDeleteRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, memberDeleteRec.Code, memberDeleteRec.Body.String())
	}
}

// TestAccountDeletionClearsAssociatedData locks the deletion contract at the HTTP
// boundary: cascading rows, immediate session loss and the avatar file itself.
func TestAccountDeletionClearsAssociatedData(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)
	updateSystemSettings(t, ctx, ownerSession.AccessToken, `{"publicRegistrationEnabled":true}`)

	memberSession, memberCookie := registerUser(t, ctx)
	member := findUserByUsername(t, ctx, "member")

	uploadReq := newAvatarUploadRequest(t, memberSession.AccessToken, func(writer *multipart.Writer) {
		part, err := writer.CreateFormFile("avatar", "avatar.png")
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := part.Write(append(pngSignature, make([]byte, 32)...)); err != nil {
			t.Fatalf("write form file: %v", err)
		}
	})
	uploadRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(uploadRec, uploadReq)
	if uploadRec.Code != http.StatusOK {
		t.Fatalf("expected upload status %d, got %d: %s", http.StatusOK, uploadRec.Code, uploadRec.Body.String())
	}
	var uploaded testSuccessEnvelope[viewerResponse]
	decodeJSONResponse(t, uploadRec.Body.Bytes(), &uploaded)
	if uploaded.Data.Identity.AvatarURL == nil {
		t.Fatal("expected an avatar URL after upload")
	}
	avatarFile := filepath.Join(ctx.dataDir, "avatars", strings.TrimPrefix(*uploaded.Data.Identity.AvatarURL, "/api/avatars/"))
	if _, err := os.Stat(avatarFile); err != nil {
		t.Fatalf("stat stored avatar: %v", err)
	}

	updateSystemSettings(t, ctx, ownerSession.AccessToken, `{"selfServiceAccountDeletionEnabled":true}`)

	deleteReq := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/account", nil)
	deleteReq.Header.Set("Authorization", "Bearer "+memberSession.AccessToken)
	deleteReq.AddCookie(memberCookie)
	deleteRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(deleteRec, deleteReq)
	if deleteRec.Code != http.StatusOK {
		t.Fatalf("expected delete status %d, got %d: %s", http.StatusOK, deleteRec.Code, deleteRec.Body.String())
	}

	if _, err := ctx.identityService.GetUserByID(context.Background(), member.ID); !errors.Is(err, identity.ErrUserNotFound) {
		t.Fatalf("GetUserByID after delete error = %v, want ErrUserNotFound", err)
	}
	assertUnauthorizedMeAndRefresh(t, ctx, memberSession.AccessToken, memberCookie)

	loginReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/login", strings.NewReader(memberLoginPayload))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected login status %d after delete, got %d", http.StatusUnauthorized, loginRec.Code)
	}

	if _, err := os.Stat(avatarFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("avatar file survived account deletion, stat error = %v", err)
	}
}

func TestOwnerCanDisableUserAndInvalidateSessions(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)
	updateSystemSettings(t, ctx, ownerSession.AccessToken, `{"publicRegistrationEnabled":true}`)

	memberSession, memberCookie := registerUser(t, ctx)
	member := findUserByUsername(t, ctx, "member")

	disableReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/management/users/"+strconv.FormatInt(member.ID, 10)+"/disable", nil)
	disableReq.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
	disableRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(disableRec, disableReq)

	if disableRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, disableRec.Code, disableRec.Body.String())
	}

	assertUnauthorizedMeAndRefresh(t, ctx, memberSession.AccessToken, memberCookie)
}

func TestRegularUserCannotAccessManagementSurfaces(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)
	updateSystemSettings(t, ctx, ownerSession.AccessToken, `{"publicRegistrationEnabled":true}`)
	memberSession, _ := registerUser(t, ctx)

	for _, tc := range []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/api/system/settings"},
		{method: http.MethodGet, path: "/api/management/users"},
		{method: http.MethodGet, path: "/api/management/system-logs/stream"},
	} {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+memberSession.AccessToken)
		rec := httptest.NewRecorder()
		ctx.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected status %d for %s %s, got %d", http.StatusForbidden, tc.method, tc.path, rec.Code)
		}
	}
}

func TestManagedUserResponsesEncodeEmptySlicesAsJSONArrays(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)

	listReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/management/users", nil)
	listReq.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
	listRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(listRec, listReq)

	if listRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, listRec.Code, listRec.Body.String())
	}
	if !strings.Contains(listRec.Body.String(), `"actions":[]`) {
		t.Fatalf("expected empty actions to encode as JSON array, got %s", listRec.Body.String())
	}
	createRec := createManagedUser(t, ctx, ownerSession.AccessToken, memberCreatePayload)
	if createRec.Actions == nil || len(createRec.Actions) != 0 {
		t.Fatalf("expected created user actions to encode as empty array, got %+v", createRec.Actions)
	}
}

func TestManagedUserResponsesIncludeLastActiveAt(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)

	created := createManagedUser(t, ctx, ownerSession.AccessToken, memberCreatePayload)
	if created.LastActiveAt != nil {
		t.Fatalf("expected newly created managed user to have no last active time, got %v", created.LastActiveAt)
	}

	// 登录本身就是被测行为：它负责写入 last_active_at，下面的列表断言才有意义。
	// loginUser 内部已断言会话 cookie 存在，这里不需要再判 nil。
	loginUser(t, ctx)

	listReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/management/users?page=1&pageSize=20", nil)
	listReq.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
	listRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(listRec, listReq)

	if listRec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, listRec.Code, listRec.Body.String())
	}

	var envelope testSuccessEnvelope[managementUsersPageResponse]
	decodeJSONResponse(t, listRec.Body.Bytes(), &envelope)

	for _, item := range envelope.Data.Items {
		if item.ID != created.ID {
			continue
		}
		if item.LastActiveAt == nil {
			t.Fatalf("expected logged-in managed user to have a last active time, got %+v", item)
		}
		return
	}

	t.Fatalf("expected to find managed user %d in list response", created.ID)
}

// The paging default lives in identity.normalizeListParams, not in the handler. This
// locks the wire answer for both the absent and the malformed case so a second default
// sneaking back into parsePositiveIntQuery cannot go unnoticed.
func TestManagementUserListAppliesDefaultPaging(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)
	ownerSession, _ := performSetup(t, ctx)

	for _, target := range []string{
		"/api/management/users",
		"/api/management/users?page=0&pageSize=abc",
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer "+ownerSession.AccessToken)
		rec := httptest.NewRecorder()
		ctx.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected status %d, got %d: %s", target, http.StatusOK, rec.Code, rec.Body.String())
		}

		var envelope testSuccessEnvelope[managementUsersPageResponse]
		decodeJSONResponse(t, rec.Body.Bytes(), &envelope)
		if envelope.Data.Page != 1 || envelope.Data.PageSize != 20 {
			t.Fatalf("%s: expected page 1 / pageSize 20, got %d / %d", target, envelope.Data.Page, envelope.Data.PageSize)
		}
	}
}

func TestSPAFallbackAndGzipStillWork(t *testing.T) {
	t.Parallel()

	ctx := newTestContext(t)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/dashboard", nil)
	rec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "<title>SPA</title>") {
		t.Fatalf("expected SPA index response, got %q", rec.Body.String())
	}

	gzipReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/dashboard", nil)
	gzipReq.Header.Set("Accept-Encoding", "gzip")
	gzipRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(gzipRec, gzipReq)
	if gzipRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip content encoding, got %q", gzipRec.Header().Get("Content-Encoding"))
	}
	if got := gunzipBody(t, gzipRec.Body.Bytes()); !strings.Contains(got, "<title>SPA</title>") {
		t.Fatalf("expected gzipped SPA body, got %q", got)
	}
}

// TestAccountCreationRejectsBlankUsernameBeforePassword locks the wire contract for a
// request that is invalid in two ways at once.
//
// Setup and registration deliberately have no username pre-check in their handlers:
// auth.ValidateNewAccount owns the order so the rule cannot drift between entry points.
// This test is what fails if the check is ever moved back into the transport layer,
// dropped, or allowed to run after the password hash.
func TestAccountCreationRejectsBlankUsernameBeforePassword(t *testing.T) {
	t.Parallel()

	expectUsernameRequired := func(t *testing.T, ctx *testContext, path string, body string) {
		t.Helper()

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		ctx.handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected status %d, got %d: %s", http.StatusBadRequest, rec.Code, rec.Body.String())
		}
		decodeErrorCode(t, rec.Body.Bytes(), string(CodeUsernameRequired))
	}

	t.Run("setup", func(t *testing.T) {
		t.Parallel()

		expectUsernameRequired(t, newTestContext(t), "/api/install/setup", `{"username":"   ","password":"short"}`)
	})

	t.Run("register", func(t *testing.T) {
		t.Parallel()

		ctx := newTestContext(t)
		ownerSession, _ := performSetup(t, ctx)
		updateSystemSettings(t, ctx, ownerSession.AccessToken, `{"publicRegistrationEnabled":true}`)

		// Both fields invalid, then only the username invalid: the code must not change.
		expectUsernameRequired(t, ctx, "/api/auth/register", `{"username":"   ","password":"short"}`)
		expectUsernameRequired(t, ctx, "/api/auth/register", `{"username":"   ","password":"member1234"}`)
	})
}

func newTestContext(t *testing.T) *testContext {
	t.Helper()

	dataDir := t.TempDir()
	distDir := createTestDist(t)

	logStream := logging.NewStream(logging.StreamOptions{
		MaxBytes:  logging.DefaultStreamMaxBytes,
		Retention: 3650 * 24 * time.Hour,
	})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	ctx := &testContext{logStream: logStream, dataDir: dataDir}
	var dispatcher *Dispatcher
	var installationService *installation.Service

	buildAPI := func(runtime *database.Runtime) http.Handler {
		store := runtime.Store
		runtimeAuthz := authorization.NewService()
		runtimeIdentity := identity.NewService(store)
		runtimePolicies := accountpolicies.NewService(store)
		runtimeSetup := setup.NewService(store)
		runtimeAuth := auth.NewService(auth.Options{
			Secret:             []byte("test-secret"),
			TTL:                time.Hour,
			RefreshIdleTTL:     7 * 24 * time.Hour,
			RefreshAbsoluteTTL: 30 * 24 * time.Hour,
		}, store, runtimeIdentity, runtimeAuthz, runtimePolicies)
		ctx.authService = runtimeAuth
		ctx.identityService = runtimeIdentity
		ctx.policiesService = runtimePolicies
		ctx.setupService = runtimeSetup
		return NewAPIHandlerWithOptions(HandlerOptions{
			Logger:          logger,
			LogStream:       logStream,
			Auth:            runtimeAuth,
			Authorization:   runtimeAuthz,
			Identity:        runtimeIdentity,
			Setup:           runtimeSetup,
			Installation:    installationService,
			AccountPolicies: runtimePolicies,
			Avatars:         avatar.New(dataDir),
			LogAPIRequests:  false,
		})
	}

	installationService, err := installation.New(context.Background(), installation.Options{
		DataDir:        dataDir,
		SelectionStore: database.NewSelectionStore(dataDir),
		Publish: func(runtime *database.Runtime) {
			dispatcher.Publish(buildAPI(runtime))
		},
	})
	if err != nil {
		t.Fatalf("failed to initialize installation: %v", err)
	}
	t.Cleanup(func() {
		if err := installationService.Close(); err != nil {
			t.Fatalf("failed to close installation: %v", err)
		}
	})

	bootstrap := NewBootstrapAPIHandler(BootstrapOptions{
		Logger:         logger,
		Installation:   installationService,
		LogAPIRequests: false,
	})
	dispatcher = NewDispatcher(os.DirFS(distDir), bootstrap)

	ctx.handler = dispatcher
	return ctx
}

func (ctx *testContext) authServiceCookieName() string {
	return auth.ResolveRefreshCookieName(auth.Options{Secret: []byte("test-secret")})
}

func performSetup(t *testing.T, ctx *testContext) (sessionResponse, *http.Cookie) {
	t.Helper()

	setupReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/install/setup", strings.NewReader(`{"username":"owner","password":"owner1234","database":{"driver":"sqlite"}}`))
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(setupRec, setupReq)

	if setupRec.Code != http.StatusCreated {
		t.Fatalf("expected status %d, got %d: %s", http.StatusCreated, setupRec.Code, setupRec.Body.String())
	}

	loginReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/login", strings.NewReader(`{"identifier":"owner","password":"owner1234"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected login status %d, got %d: %s", http.StatusOK, loginRec.Code, loginRec.Body.String())
	}

	var envelope testSuccessEnvelope[sessionResponse]
	decodeJSONResponse(t, loginRec.Body.Bytes(), &envelope)
	return envelope.Data, findCookie(loginRec.Result().Cookies(), ctx.authServiceCookieName())
}

func updateSystemSettings(t *testing.T, ctx *testContext, token string, payload string) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/system/settings", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}
}

// 所有用例共用同一个 member 账号。注册、登录、管理端建号必须引用同一份凭据：
// 这些用例是「先建号/注册、再登录、最后断言状态」的链条，任一处漏改都只会退化成
// 401，看不出真正失败的断言。新增请求体时也拼在这里，不要另写字面量。
const (
	memberUsername = "member"
	memberEmail    = "member@example.com"
	memberPassword = "member1234"

	memberRegisterPayload = `{"username":"` + memberUsername + `","email":"` + memberEmail + `","password":"` + memberPassword + `"}`
	memberLoginPayload    = `{"identifier":"` + memberUsername + `","password":"` + memberPassword + `"}`
	memberCreatePayload   = `{"username":"` + memberUsername + `","password":"` + memberPassword + `"}`
)

func registerUser(t *testing.T, ctx *testContext) (sessionResponse, *http.Cookie) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/register", strings.NewReader(memberRegisterPayload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected status %d, got %d: %s", http.StatusCreated, rec.Code, rec.Body.String())
	}

	var envelope testSuccessEnvelope[sessionResponse]
	decodeJSONResponse(t, rec.Body.Bytes(), &envelope)
	return envelope.Data, findCookie(rec.Result().Cookies(), ctx.authServiceCookieName())
}

func loginUser(t *testing.T, ctx *testContext) *http.Cookie {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/login", strings.NewReader(memberLoginPayload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d: %s", http.StatusOK, rec.Code, rec.Body.String())
	}

	cookie := findCookie(rec.Result().Cookies(), ctx.authServiceCookieName())
	if cookie == nil {
		t.Fatal("login response is missing the session cookie")
	}
	return cookie
}

func createManagedUser(t *testing.T, ctx *testContext, token string, payload string) managedUserResponse {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/management/users", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected status %d, got %d: %s", http.StatusCreated, rec.Code, rec.Body.String())
	}

	var envelope testSuccessEnvelope[managedUserResponse]
	decodeJSONResponse(t, rec.Body.Bytes(), &envelope)
	return envelope.Data
}

func findUserByUsername(t *testing.T, ctx *testContext, username string) identity.User {
	t.Helper()

	list, err := ctx.identityService.ListUsers(context.Background(), identity.ListUsersParams{Query: username, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("failed to list users: %v", err)
	}
	for _, item := range list.Items {
		if item.Username == username {
			return item
		}
	}
	t.Fatalf("user %q not found", username)
	return identity.User{}
}

func assertUnauthorizedMeAndRefresh(t *testing.T, ctx *testContext, accessToken string, refreshCookie *http.Cookie) {
	t.Helper()

	meReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+accessToken)
	meRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected status %d, got %d", http.StatusUnauthorized, meRec.Code)
	}

	refreshReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/refresh", nil)
	refreshReq.AddCookie(refreshCookie)
	refreshRec := httptest.NewRecorder()
	ctx.handler.ServeHTTP(refreshRec, refreshReq)
	if refreshRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected status %d, got %d", http.StatusUnauthorized, refreshRec.Code)
	}
}

func createTestDist(t *testing.T) string {
	t.Helper()

	distDir := t.TempDir()
	assetsDir := filepath.Join(distDir, "assets")

	if err := os.MkdirAll(assetsDir, 0o750); err != nil {
		t.Fatalf("failed to create asset directory: %v", err)
	}

	writeTestFile(t, filepath.Join(distDir, "index.html"), "<!doctype html><html><head><title>SPA</title></head><body>index</body></html>")
	writeGzipFile(t, filepath.Join(distDir, "index.html.gz"), "<!doctype html><html><head><title>SPA</title></head><body>index</body></html>")
	writeTestFile(t, filepath.Join(assetsDir, "app.js"), "console.log('spa asset')\n")
	writeGzipFile(t, filepath.Join(assetsDir, "app.js.gz"), "console.log('spa asset')\n")

	return distDir
}

func writeTestFile(t *testing.T, filename string, content string) {
	t.Helper()
	if err := os.WriteFile(filename, []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write %s: %v", filename, err)
	}
}

func writeGzipFile(t *testing.T, filename string, content string) {
	t.Helper()

	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write([]byte(content)); err != nil {
		t.Fatalf("failed to gzip %s: %v", filename, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("failed to finalize gzip %s: %v", filename, err)
	}
	if err := os.WriteFile(filename, compressed.Bytes(), 0o600); err != nil {
		t.Fatalf("failed to write %s: %v", filename, err)
	}
}

func decodeJSONResponse(t *testing.T, payload []byte, dst any) {
	t.Helper()
	if err := json.Unmarshal(payload, dst); err != nil {
		t.Fatalf("failed to decode JSON response: %v; payload=%s", err, string(payload))
	}
}

func decodeErrorCode(t *testing.T, payload []byte, wantCode string) {
	t.Helper()

	var envelope testErrorEnvelope
	decodeJSONResponse(t, payload, &envelope)
	if envelope.Error.Code != wantCode {
		t.Fatalf("expected error code %q, got %q", wantCode, envelope.Error.Code)
	}
}

func gunzipBody(t *testing.T, body []byte) string {
	t.Helper()

	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("failed to create gzip reader: %v", err)
	}
	defer func() {
		if closeErr := reader.Close(); closeErr != nil {
			t.Errorf("close gzip reader: %v", closeErr)
		}
	}()

	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("failed to decode gzip body: %v", err)
	}
	return string(decoded)
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}
