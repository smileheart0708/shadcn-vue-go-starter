package httpapi

import "github.com/go-chi/chi/v5"

// Public: readable before setup completes, no session required.
func registerPublicAuthRoutes(r chi.Router, api *API) {
	r.Get("/api/auth/public-config", api.publicAuthConfigHandler)
}

// Requires a completed setup, but no session.
func registerAuthFlowRoutes(r chi.Router, api *API) {
	r.Post("/api/auth/login", api.loginHandler)
	r.Post("/api/auth/register", api.registerHandler)
	r.Post("/api/auth/refresh", api.refreshHandler)
	r.Post("/api/auth/logout", api.logoutHandler)
}

// Requires a session.
func registerSessionRoutes(r chi.Router, api *API) {
	r.Get("/api/auth/me", api.meHandler)
}
