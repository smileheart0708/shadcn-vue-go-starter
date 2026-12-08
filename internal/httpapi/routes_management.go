package httpapi

import (
	"github.com/go-chi/chi/v5"
	"main/internal/authorization"
)

// Requires a session plus the action's capability. The session gate is applied by the
// composition root; each route declares only what action it authorizes.
func registerManagementRoutes(r chi.Router, api *API) {
	r.With(RequireCapability(authorization.CapabilityManagementUsersRead)).
		Get("/api/management/users", api.listManagementUsersHandler)
	r.With(RequireCapability(authorization.CapabilityManagementUsersCreate)).
		Post("/api/management/users", api.createManagementUserHandler)
	r.With(RequireCapability(authorization.CapabilityManagementUsersUpdate)).
		Patch("/api/management/users/{id}", api.updateManagementUserHandler)
	r.With(RequireCapability(authorization.CapabilityManagementUsersDisable)).
		Post("/api/management/users/{id}/disable", api.disableManagementUserHandler)
	r.With(RequireCapability(authorization.CapabilityManagementUsersEnable)).
		Post("/api/management/users/{id}/enable", api.enableManagementUserHandler)
}
