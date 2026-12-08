package httpapi

import "github.com/go-chi/chi/v5"

// registerSharedRoutes registers the routes both the setup-only router and the full
// router must expose, so the setup contract has a single registration point.
func registerSharedRoutes(r chi.Router, api *API) {
	r.Get("/api/healthz", healthz)
	r.Get("/api/install/state", api.installStateHandler)
	r.Post("/api/install/setup", api.installSetupHandler)
}
