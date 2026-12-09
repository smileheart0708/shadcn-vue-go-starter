package httpapi

import (
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"main/internal/accountpolicies"
	"main/internal/auth"
	"main/internal/authorization"
	"main/internal/avatar"
	"main/internal/identity"
	"main/internal/installation"
	"main/internal/logging"
	"main/internal/setup"
)

type API struct {
	auth          *auth.Service
	authorization *authorization.Service
	identities    *identity.Service
	setup         *setup.Service
	installation  *installation.Service
	policies      *accountpolicies.Service
	avatars       *avatar.Store
	logger        *slog.Logger
	logStream     *logging.Stream
	authLimiter   *authRateLimiter
}

type viewerIdentityResponse struct {
	ID        int64   `json:"id"`
	Username  string  `json:"username"`
	Email     *string `json:"email"`
	AvatarURL *string `json:"avatarUrl"`
	Status    string  `json:"status"`
}

// viewerAuthorizationResponse is the transport shape of a permission set.
//
// It is a separate type from authorization.ViewerAuthorization on purpose: the
// domain model stores typed capabilities, while the wire contract stays a list of
// strings. Renaming a JSON field therefore never reaches the permission model.
type viewerAuthorizationResponse struct {
	Role         string   `json:"role"`
	Capabilities []string `json:"capabilities"`
}

type viewerResponse struct {
	Identity      viewerIdentityResponse      `json:"identity"`
	Authorization viewerAuthorizationResponse `json:"authorization"`
}

type sessionResponse struct {
	AccessToken string         `json:"accessToken"`
	TokenType   string         `json:"tokenType"`
	ExpiresAt   time.Time      `json:"expiresAt"`
	Viewer      viewerResponse `json:"viewer"`
}

type managedUserResponse struct {
	ID           int64      `json:"id"`
	Username     string     `json:"username"`
	Email        *string    `json:"email"`
	AvatarURL    *string    `json:"avatarUrl"`
	Role         string     `json:"role"`
	Status       string     `json:"status"`
	LastActiveAt *time.Time `json:"lastActiveAt"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
	Actions      []string   `json:"actions"`
}

func toViewerAuthorizationResponse(viewer authorization.ViewerAuthorization) viewerAuthorizationResponse {
	capabilities := make([]string, len(viewer.Capabilities))
	for index, capability := range viewer.Capabilities {
		capabilities[index] = string(capability)
	}

	return viewerAuthorizationResponse{
		Role:         viewer.Role,
		Capabilities: capabilities,
	}
}

type installStateResponse struct {
	Phase          string     `json:"phase"`
	DatabaseDriver *string    `json:"databaseDriver"`
	OwnerUserID    *int64     `json:"ownerUserId"`
	CompletedAt    *time.Time `json:"completedAt"`
}

// requireActor returns the actor RequireAuth put on the request context.
//
// The middleware already rejects unauthenticated requests, so the `false` branch only
// fires for a route registered without it. Keeping the check here instead of copying it
// into every handler means a forgotten middleware fails closed with the same 401
// everywhere, and the defensive branch cannot drift between endpoints.
func (api *API) requireActor(w http.ResponseWriter, r *http.Request) (auth.Actor, bool) {
	actor, ok := auth.ActorFromContext(r.Context())
	if !ok {
		writeError(w, r, CodeUnauthorized)
	}
	return actor, ok
}

func (api *API) toViewerResponse(viewer auth.Viewer) viewerResponse {
	return viewerResponse{
		Identity: viewerIdentityResponse{
			ID:        viewer.User.ID,
			Username:  viewer.User.Username,
			Email:     viewer.User.Email,
			AvatarURL: api.toAvatarURL(viewer.User.AvatarPath),
			Status:    viewer.User.Status,
		},
		Authorization: toViewerAuthorizationResponse(viewer.Authorization),
	}
}

func (api *API) toSessionResponse(result auth.SessionResult) sessionResponse {
	return sessionResponse{
		AccessToken: result.AccessToken,
		TokenType:   "Bearer",
		ExpiresAt:   result.ExpiresAt,
		Viewer:      api.toViewerResponse(result.Viewer),
	}
}

func (api *API) toManagedUserResponse(user identity.User, actions []identity.ManagedUserAction) managedUserResponse {
	return managedUserResponse{
		ID:           user.ID,
		Username:     user.Username,
		Email:        user.Email,
		AvatarURL:    api.toAvatarURL(user.AvatarPath),
		Role:         user.Role,
		Status:       user.Status,
		LastActiveAt: user.LastActiveAt,
		CreatedAt:    user.CreatedAt,
		UpdatedAt:    user.UpdatedAt,
		Actions:      managedUserActionsToStrings(actions),
	}
}

// managedUserActionsToStrings converts the actions to their wire strings.
func managedUserActionsToStrings(actions []identity.ManagedUserAction) []string {
	values := make([]string, len(actions))
	for index, action := range actions {
		values[index] = string(action)
	}

	return values
}

func (api *API) toAvatarURL(avatarPath *string) *string {
	if avatarPath == nil {
		return nil
	}
	filename := filepath.Base(strings.TrimSpace(*avatarPath))
	if filename == "" || filename == "." {
		return nil
	}
	url := "/api/avatars/" + filename
	return &url
}
