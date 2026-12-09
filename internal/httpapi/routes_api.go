package httpapi

import (
	"github.com/go-chi/chi/v5"
	"main/internal/authorization"
)

func registerInstallRoutes(r chi.Router, h installHandler) {
	r.Get("/api/healthz", healthz)
	r.Get("/api/install/state", h.installStateHandler)
	r.Post("/api/install/setup", h.installSetupHandler)
}

func installedRoutes(api *API) chi.Router {
	r := chi.NewRouter()
	r.Get("/api/auth/public-config", api.publicAuthConfigHandler)
	// Image requests use the random public filename without a bearer token.
	r.Get("/api/avatars/{filename}", api.avatarHandler)
	// Dispatcher exposes this router only after installation is durably complete.
	r.Post("/api/auth/login", api.loginHandler)
	r.Post("/api/auth/register", api.registerHandler)
	r.Post("/api/auth/refresh", api.refreshHandler)
	r.Post("/api/auth/logout", api.logoutHandler)
	r.Group(func(r chi.Router) {
		r.Use(RequireAuth(api.auth))
		r.Get("/api/auth/me", api.meHandler)
		r.Patch("/api/account/profile", api.updateProfileHandler)
		r.Post("/api/account/avatar", api.updateAvatarHandler)
		r.Post("/api/account/password", api.changePasswordHandler)
		r.Delete("/api/account", api.deleteAccountHandler)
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
		r.With(RequireCapability(authorization.CapabilitySystemSettingsRead)).
			Get("/api/system/settings", api.getAccountPoliciesHandler)
		r.With(RequireCapability(authorization.CapabilitySystemSettingsUpdate)).
			Patch("/api/system/settings", api.updateAccountPoliciesHandler)
		r.With(RequireCapability(authorization.CapabilityManagementSystemLogsRead)).
			Get("/api/management/system-logs/stream", api.streamSystemLogsHandler)
	})
	return r
}
