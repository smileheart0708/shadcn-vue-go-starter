package httpapi

import "github.com/go-chi/chi/v5"

// Public on purpose: <img> cannot attach the in-memory bearer token, and the random
// name is the capability URL. Do not move this under RequireAuth.
func registerPublicAvatarRoute(r chi.Router, api *API) {
	r.Get("/api/avatars/{filename}", api.avatarHandler)
}

// Requires a session.
func registerAccountRoutes(r chi.Router, api *API) {
	r.Patch("/api/account/profile", api.updateProfileHandler)
	r.Post("/api/account/avatar", api.updateAvatarHandler)
	r.Post("/api/account/password", api.changePasswordHandler)
	r.Delete("/api/account", api.deleteAccountHandler)
}
