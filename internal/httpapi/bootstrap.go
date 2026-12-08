package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"main/internal/installation"
)

type BootstrapOptions struct {
	Logger         *slog.Logger
	Installation   *installation.Service
	LogAPIRequests bool
}

// NewBootstrapAPIHandler serves only setup and the public frontend state while no
// database (or no completed installation) exists. Any other API route answers
// setup_required so clients see the same contract as the full application.
func NewBootstrapAPIHandler(options BootstrapOptions) http.Handler {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	api := &API{
		installation: options.Installation,
		logger:       logger,
	}

	r := chi.NewRouter()
	r.Use(withErrorLogger(logger))
	if options.LogAPIRequests {
		r.Use(requestLogger(logger))
	}

	registerSharedRoutes(r, api)
	r.Get("/api/auth/public-config", func(w http.ResponseWriter, _ *http.Request) {
		// Same response type as the installed handler: registration cannot be enabled
		// before an owner exists, so the bootstrap answer is a fixed false with the
		// identical body shape.
		writeSuccessJSON(w, http.StatusOK, publicAuthConfigResponse{RegistrationEnabled: false})
	})
	// Everything else under /api answers setup_required, matching the full app's
	// contract for an uninitialized install.
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, CodeSetupRequired)
	})

	return r
}
