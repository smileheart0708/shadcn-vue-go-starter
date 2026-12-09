package httpapi

import (
	"errors"
	"net/http"
	"time"

	"main/internal/account"
	"main/internal/auth"
	"main/internal/authorization"
)

type loginRequest struct {
	Identifier string `json:"identifier"`
	Password   string `json:"password"`
}

type registerRequest struct {
	Username string  `json:"username"`
	Email    *string `json:"email"`
	Password string  `json:"password"`
}

type logoutResponse struct {
	LoggedOut bool `json:"loggedOut"`
}

type publicAuthConfigResponse struct {
	RegistrationEnabled bool `json:"registrationEnabled"`
}

func (api *API) publicAuthConfigHandler(w http.ResponseWriter, r *http.Request) {
	policies, err := api.accounts.GetPolicies(r.Context())
	if err != nil {
		writeError(w, r, CodeInternalError, err)
		return
	}
	writeSuccessJSON(w, http.StatusOK, publicAuthConfigResponse{RegistrationEnabled: policies.PublicRegistrationEnabled})
}

func (api *API) loginHandler(w http.ResponseWriter, r *http.Request) {
	ip, userAgent := requestMetadata(r)
	if !api.allowAuthAttempt(w, r, "login:"+ip, loginAttemptsPerWindow) {
		return
	}

	var payload loginRequest
	if err := decodeJSON(r.Context(), w, r, &payload); err != nil {
		writeError(w, r, CodeInvalidRequest, err)
		return
	}

	result, err := api.auth.Login(r.Context(), payload.Identifier, payload.Password, ip, userAgent)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	api.cookie.set(w, result.RefreshToken)
	writeSuccessJSON(w, http.StatusOK, toSessionResponse(result))
}

func (api *API) registerHandler(w http.ResponseWriter, r *http.Request) {
	ip, userAgent := requestMetadata(r)
	if !api.allowAuthAttempt(w, r, "register:"+ip, registerAttemptsPerWindow) {
		return
	}

	var payload registerRequest
	if err := decodeJSON(r.Context(), w, r, &payload); err != nil {
		writeError(w, r, CodeInvalidRequest, err)
		return
	}
	result, err := api.auth.Register(r.Context(), account.NewUser{
		Username: payload.Username,
		Email:    payload.Email,
		Password: payload.Password,
	}, ip, userAgent)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	api.cookie.set(w, result.RefreshToken)
	writeSuccessJSON(w, http.StatusCreated, toSessionResponse(result))
}

func (api *API) refreshHandler(w http.ResponseWriter, r *http.Request) {
	rawToken, err := api.cookie.read(r)
	if err != nil {
		api.cookie.clear(w)
		writeError(w, r, CodeInvalidToken, err)
		return
	}

	result, err := api.auth.Refresh(r.Context(), rawToken)
	if err != nil {
		// Only a session the client must discard clears the cookie and answers 401.
		// On infrastructure failures the cookie is kept so a later page load can recover;
		// the SPA still redirects for this request because it resets on any refresh error.
		if auth.IsSessionInvalidError(err) {
			api.cookie.clear(w)
			writeError(w, r, CodeInvalidToken, err)
			return
		}
		writeError(w, r, CodeInternalError, err)
		return
	}

	api.cookie.set(w, result.RefreshToken)
	writeSuccessJSON(w, http.StatusOK, toSessionResponse(result))
}

func (api *API) logoutHandler(w http.ResponseWriter, r *http.Request) {
	rawToken, err := api.cookie.read(r)
	if err == nil {
		if logoutErr := api.auth.Logout(r.Context(), rawToken); logoutErr != nil && !errors.Is(logoutErr, auth.ErrInvalidRefreshToken) {
			writeError(w, r, CodeInternalError, logoutErr)
			return
		}
	}

	api.cookie.clear(w)
	writeSuccessJSON(w, http.StatusOK, logoutResponse{LoggedOut: true})
}

func (api *API) meHandler(w http.ResponseWriter, r *http.Request) {
	actor, ok := requireActor(w, r)
	if !ok {
		return
	}

	writeSuccessJSON(w, http.StatusOK, toViewerResponse(actor.Viewer))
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

func toViewerResponse(viewer auth.Viewer) viewerResponse {
	return viewerResponse{
		Identity: viewerIdentityResponse{
			ID:        viewer.User.ID,
			Username:  viewer.User.Username,
			Email:     viewer.User.Email,
			AvatarURL: toAvatarURL(viewer.User.AvatarPath),
			Status:    viewer.User.Status,
		},
		Authorization: toViewerAuthorizationResponse(viewer.Authorization),
	}
}

func toSessionResponse(result auth.SessionResult) sessionResponse {
	return sessionResponse{
		AccessToken: result.AccessToken,
		TokenType:   "Bearer",
		ExpiresAt:   result.ExpiresAt,
		Viewer:      toViewerResponse(result.Viewer),
	}
}
