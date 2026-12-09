package httpapi

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"main/internal/accountpolicies"
	"main/internal/auth"
	"main/internal/authorization"
	"main/internal/avatar"
	"main/internal/identity"
	"main/internal/installation"
	"main/internal/logging"
	"main/internal/setup"
)

type HandlerOptions struct {
	Logger          *slog.Logger
	LogStream       *logging.Stream
	Auth            *auth.Service
	Authorization   *authorization.Service
	Identity        *identity.Service
	Setup           *setup.Service
	Installation    *installation.Service
	AccountPolicies *accountpolicies.Service
	Avatars         *avatar.Store
	LogAPIRequests  bool
}

func NewAPIHandlerWithOptions(options HandlerOptions) http.Handler {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}

	apiService := &API{
		auth:          options.Auth,
		authorization: options.Authorization,
		identities:    options.Identity,
		setup:         options.Setup,
		installation:  options.Installation,
		policies:      options.AccountPolicies,
		avatars:       options.Avatars,
		logger:        logger,
		logStream:     options.LogStream,
		authLimiter:   newAuthRateLimiter(),
	}

	return newAPIRouter(apiService, logger, options.LogAPIRequests)
}

// newAPIRouter is the composition root for the full API. It declares the cross-domain
// access gates (setup, then auth) once, so a protected route cannot be registered
// without them; each domain registrar only maps paths to handlers and the capability
// that action requires.
func newAPIRouter(api *API, logger *slog.Logger, logRequests bool) chi.Router {
	r := chi.NewRouter()
	r.Use(withErrorLogger(logger))
	if logRequests {
		r.Use(requestLogger(logger))
	}

	registerSharedRoutes(r, api)
	registerPublicAuthRoutes(r, api)
	registerPublicAvatarRoute(r, api)

	r.Group(func(r chi.Router) {
		r.Use(RequireSetupCompleted(api.setup))
		registerAuthFlowRoutes(r, api)

		r.Group(func(r chi.Router) {
			r.Use(RequireAuth(api.auth))
			registerSessionRoutes(r, api)
			registerAccountRoutes(r, api)
			registerManagementRoutes(r, api)
			registerSystemRoutes(r, api)
		})
	})

	return r
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func isAPIRequest(requestPath string) bool {
	return requestPath == "/api" || strings.HasPrefix(requestPath, "/api/")
}
