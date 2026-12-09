package httpapi

import (
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"main/internal/account"
	"main/internal/auth"
	"main/internal/avatar"
	"main/internal/installation"
	"main/internal/logging"
)

type API struct {
	cookie      RefreshCookie
	auth        *auth.Service
	accounts    *account.Service
	avatars     *avatar.Store
	logger      *slog.Logger
	logStream   *logging.Stream
	authLimiter *authRateLimiter
}

type InstalledOptions struct {
	Cookie    RefreshCookie
	Logger    *slog.Logger
	LogStream *logging.Stream
	Auth      *auth.Service
	Accounts  *account.Service
	Avatars   *avatar.Store
}

func NewInstalledAPI(options InstalledOptions) http.Handler {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}

	apiService := &API{
		cookie:      options.Cookie,
		auth:        options.Auth,
		accounts:    options.Accounts,
		avatars:     options.Avatars,
		logger:      logger,
		logStream:   options.LogStream,
		authLimiter: newAuthRateLimiter(),
	}

	return installedRoutes(apiService)
}

// NewHandler keeps installation routes reachable throughout the process lifetime.
func NewHandler(assets fs.FS, install *installation.Service, dispatch *Dispatcher, logger *slog.Logger, logRequests bool) http.Handler {
	r := chi.NewRouter()
	r.Use(withErrorLogger(logger))
	if logRequests {
		r.Use(requestLogger(logger))
	}
	registerInstallRoutes(r, installHandler{service: install})
	r.NotFound(dispatch.ServeHTTP)
	spa := newSPAHandler(assets)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if isAPIRequest(req.URL.Path) {
			r.ServeHTTP(w, req)
			return
		}
		spa.ServeHTTP(w, req)
	})
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func isAPIRequest(requestPath string) bool {
	return requestPath == "/api" || strings.HasPrefix(requestPath, "/api/")
}
