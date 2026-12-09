package httpapi

import (
	"errors"
	"net/http"

	"main/internal/accountpolicies"
	"main/internal/auth"
	"main/internal/installation"
)

type installSetupRequest struct {
	Username string                  `json:"username"`
	Password string                  `json:"password"`
	Database *installDatabaseRequest `json:"database"`
}

type installDatabaseRequest struct {
	Driver     string                    `json:"driver"`
	PostgreSQL *installPostgreSQLRequest `json:"postgresql"`
}

type installPostgreSQLRequest struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	Username string `json:"username"`
	Password string `json:"password"`
	SSLMode  string `json:"sslMode"`
}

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

type passwordChangedResponse struct {
	PasswordChanged bool `json:"passwordChanged"`
}

func (api *API) installStateHandler(w http.ResponseWriter, r *http.Request) {
	writeSuccessJSON(w, http.StatusOK, toInstallStateResponse(api.installation.State()))
}

func (api *API) installSetupHandler(w http.ResponseWriter, r *http.Request) {
	var payload installSetupRequest
	if err := decodeJSON(r.Context(), w, r, &payload); err != nil {
		writeError(w, r, CodeInvalidRequest, err)
		return
	}
	state, err := api.installation.Complete(r.Context(), installation.CompleteInput{
		Username: payload.Username,
		Password: payload.Password,
		Database: toInstallationDatabase(payload.Database),
	})
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	writeSuccessJSON(w, http.StatusCreated, toInstallStateResponse(state))
}

func toInstallStateResponse(state installation.State) installStateResponse {
	var databaseDriver *string
	if state.DatabaseDriver != "" {
		driver := state.DatabaseDriver
		databaseDriver = &driver
	}
	return installStateResponse{
		Phase:          string(state.Phase),
		DatabaseDriver: databaseDriver,
		OwnerUserID:    state.OwnerUserID,
		CompletedAt:    state.CompletedAt,
	}
}

func toInstallationDatabase(input *installDatabaseRequest) *installation.DatabaseInput {
	if input == nil {
		return nil
	}
	databaseInput := &installation.DatabaseInput{Driver: input.Driver}
	if input.PostgreSQL != nil {
		databaseInput.PostgreSQL = &installation.PostgreSQLConfig{
			Host:     input.PostgreSQL.Host,
			Port:     input.PostgreSQL.Port,
			Database: input.PostgreSQL.Database,
			Username: input.PostgreSQL.Username,
			Password: input.PostgreSQL.Password,
			SSLMode:  input.PostgreSQL.SSLMode,
		}
	}
	return databaseInput
}

// publicAuthConfigResponse is the transport shape of /api/auth/public-config. It is a
// separate type from accountpolicies.PublicAuthConfig so the response field name cannot
// change just because the domain field was renamed; the bootstrap handler serves the
// same endpoint and shares this type.
type publicAuthConfigResponse struct {
	RegistrationEnabled bool `json:"registrationEnabled"`
}

func toPublicAuthConfigResponse(config accountpolicies.PublicAuthConfig) publicAuthConfigResponse {
	return publicAuthConfigResponse{RegistrationEnabled: config.RegistrationEnabled}
}

func (api *API) publicAuthConfigHandler(w http.ResponseWriter, r *http.Request) {
	config, err := api.policies.PublicAuthConfig(r.Context())
	if err != nil {
		writeError(w, r, CodeInternalError, err)
		return
	}
	writeSuccessJSON(w, http.StatusOK, toPublicAuthConfigResponse(config))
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

	api.auth.SetRefreshCookie(w, r, result.RefreshToken)
	writeSuccessJSON(w, http.StatusOK, api.toSessionResponse(result))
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
	result, err := api.auth.Register(r.Context(), auth.RegisterParams{
		Username: payload.Username,
		Email:    payload.Email,
		Password: payload.Password,
	}, ip, userAgent)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	api.auth.SetRefreshCookie(w, r, result.RefreshToken)
	writeSuccessJSON(w, http.StatusCreated, api.toSessionResponse(result))
}

func (api *API) refreshHandler(w http.ResponseWriter, r *http.Request) {
	rawToken, err := api.auth.ReadRefreshCookie(r)
	if err != nil {
		api.auth.ClearRefreshCookie(w, r)
		writeError(w, r, CodeInvalidToken, err)
		return
	}

	result, err := api.auth.Refresh(r.Context(), rawToken)
	if err != nil {
		// Only a session the client must discard clears the cookie and answers 401.
		// On infrastructure failures the cookie is kept so a later page load can recover;
		// the SPA still redirects for this request because it resets on any refresh error.
		if auth.IsSessionInvalidError(err) {
			api.auth.ClearRefreshCookie(w, r)
			writeError(w, r, CodeInvalidToken, err)
			return
		}
		writeError(w, r, CodeInternalError, err)
		return
	}

	api.auth.SetRefreshCookie(w, r, result.RefreshToken)
	writeSuccessJSON(w, http.StatusOK, api.toSessionResponse(result))
}

func (api *API) logoutHandler(w http.ResponseWriter, r *http.Request) {
	rawToken, err := api.auth.ReadRefreshCookie(r)
	if err == nil {
		if logoutErr := api.auth.Logout(r.Context(), rawToken); logoutErr != nil && !errors.Is(logoutErr, auth.ErrInvalidRefreshToken) {
			writeError(w, r, CodeInternalError, logoutErr)
			return
		}
	}

	api.auth.ClearRefreshCookie(w, r)
	writeSuccessJSON(w, http.StatusOK, logoutResponse{LoggedOut: true})
}

func (api *API) meHandler(w http.ResponseWriter, r *http.Request) {
	actor, ok := api.requireActor(w, r)
	if !ok {
		return
	}

	writeSuccessJSON(w, http.StatusOK, api.toViewerResponse(auth.Viewer{
		User:          actor.User,
		Authorization: actor.Authorization,
	}))
}
