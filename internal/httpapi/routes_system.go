package httpapi

import (
	"github.com/go-chi/chi/v5"
	"main/internal/authorization"
)

// Requires a session plus the action's capability.
func registerSystemRoutes(r chi.Router, api *API) {
	r.With(RequireCapability(authorization.CapabilitySystemSettingsRead)).
		Get("/api/system/settings", api.getAccountPoliciesHandler)
	r.With(RequireCapability(authorization.CapabilitySystemSettingsUpdate)).
		Patch("/api/system/settings", api.updateAccountPoliciesHandler)
	r.With(RequireCapability(authorization.CapabilityManagementSystemLogsRead)).
		Get("/api/management/system-logs/stream", api.streamSystemLogsHandler)
}
