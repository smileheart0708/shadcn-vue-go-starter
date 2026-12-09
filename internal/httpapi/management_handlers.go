package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"main/internal/account"
)

type accountPoliciesResponse struct {
	PublicRegistrationEnabled         bool `json:"publicRegistrationEnabled"`
	SelfServiceAccountDeletionEnabled bool `json:"selfServiceAccountDeletionEnabled"`
}

type updateAccountPoliciesRequest struct {
	PublicRegistrationEnabled         *bool `json:"publicRegistrationEnabled"`
	SelfServiceAccountDeletionEnabled *bool `json:"selfServiceAccountDeletionEnabled"`
}

type managementUsersPageResponse struct {
	Items    []managedUserResponse `json:"items"`
	Page     int                   `json:"page"`
	PageSize int                   `json:"pageSize"`
	Total    int                   `json:"total"`
}

type createManagementUserRequest struct {
	Username string  `json:"username"`
	Email    *string `json:"email"`
	Password string  `json:"password"`
}

type updateManagementUserRequest struct {
	Username string  `json:"username"`
	Email    *string `json:"email"`
}

func (api *API) getAccountPoliciesHandler(w http.ResponseWriter, r *http.Request) {
	policies, err := api.accounts.GetPolicies(r.Context())
	if err != nil {
		writeError(w, r, CodeInternalError, err)
		return
	}
	writeSuccessJSON(w, http.StatusOK, toAccountPoliciesResponse(policies))
}

func (api *API) updateAccountPoliciesHandler(w http.ResponseWriter, r *http.Request) {
	var payload updateAccountPoliciesRequest
	if err := decodeJSON(r.Context(), w, r, &payload); err != nil {
		writeError(w, r, CodeInvalidRequest, err)
		return
	}

	policies, err := api.accounts.UpdatePolicies(r.Context(), account.PolicyUpdate{
		PublicRegistrationEnabled:         payload.PublicRegistrationEnabled,
		SelfServiceAccountDeletionEnabled: payload.SelfServiceAccountDeletionEnabled,
	})
	if err != nil {
		writeError(w, r, CodeInternalError, err)
		return
	}

	writeSuccessJSON(w, http.StatusOK, toAccountPoliciesResponse(policies))
}

func (api *API) listManagementUsersHandler(w http.ResponseWriter, r *http.Request) {
	actor, ok := requireActor(w, r)
	if !ok {
		return
	}

	result, err := api.accounts.ListManagedUsers(r.Context(), actor.User, account.ListUsersParams{
		Query:    r.URL.Query().Get("q"),
		Status:   r.URL.Query().Get("status"),
		Page:     parsePositiveIntQuery(r, "page"),
		PageSize: parsePositiveIntQuery(r, "pageSize"),
	})
	if err != nil {
		writeError(w, r, CodeInternalError, err)
		return
	}

	items := make([]managedUserResponse, 0, len(result.Items))
	for _, item := range result.Items {
		items = append(items, toManagedUserResponse(item))
	}

	writeSuccessJSON(w, http.StatusOK, managementUsersPageResponse{
		Items:    items,
		Page:     result.Page,
		PageSize: result.PageSize,
		Total:    result.Total,
	})
}

func (api *API) createManagementUserHandler(w http.ResponseWriter, r *http.Request) {
	var payload createManagementUserRequest
	if err := decodeJSON(r.Context(), w, r, &payload); err != nil {
		writeError(w, r, CodeInvalidRequest, err)
		return
	}
	actor, ok := requireActor(w, r)
	if !ok {
		return
	}
	created, err := api.accounts.CreateManagedUser(r.Context(), actor.User, account.NewUser{
		Username: payload.Username,
		Email:    payload.Email,
		Password: payload.Password,
	})
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	writeSuccessJSON(w, http.StatusCreated, toManagedUserResponse(created))
}

func (api *API) updateManagementUserHandler(w http.ResponseWriter, r *http.Request) {
	actor, ok := requireActor(w, r)
	if !ok {
		return
	}

	targetID, ok := parseInt64PathValue(w, r, "id")
	if !ok {
		return
	}

	var payload updateManagementUserRequest
	if err := decodeJSON(r.Context(), w, r, &payload); err != nil {
		writeError(w, r, CodeInvalidRequest, err)
		return
	}
	updated, err := api.accounts.UpdateManagedUser(r.Context(), actor.User, targetID, account.UpdateManagedUserParams{
		Username: payload.Username,
		Email:    payload.Email,
	})
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	writeSuccessJSON(w, http.StatusOK, toManagedUserResponse(updated))
}

func (api *API) disableManagementUserHandler(w http.ResponseWriter, r *http.Request) {
	api.setManagementUserStatusHandler(w, r, false)
}

func (api *API) enableManagementUserHandler(w http.ResponseWriter, r *http.Request) {
	api.setManagementUserStatusHandler(w, r, true)
}

func (api *API) setManagementUserStatusHandler(w http.ResponseWriter, r *http.Request, enabled bool) {
	actor, ok := requireActor(w, r)
	if !ok {
		return
	}

	targetID, ok := parseInt64PathValue(w, r, "id")
	if !ok {
		return
	}

	updated, err := api.accounts.SetManagedUserEnabled(r.Context(), actor.User, targetID, enabled)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	writeSuccessJSON(w, http.StatusOK, toManagedUserResponse(updated))
}

func toAccountPoliciesResponse(policies account.Policies) accountPoliciesResponse {
	return accountPoliciesResponse{
		PublicRegistrationEnabled:         policies.PublicRegistrationEnabled,
		SelfServiceAccountDeletionEnabled: policies.SelfServiceAccountDeletionEnabled,
	}
}

// parsePositiveIntQuery answers 0 for a value that is absent or unusable. The default
// and the upper bound live in account.normalizeListParams only: repeating them here
// is how a paging contract ends up with two different sets of numbers.
func parsePositiveIntQuery(r *http.Request, key string) int {
	parsed, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get(key)))
	if err != nil || parsed <= 0 {
		return 0
	}
	return parsed
}

func parseInt64PathValue(w http.ResponseWriter, r *http.Request, key string) (int64, bool) {
	raw := strings.TrimSpace(chi.URLParam(r, key))
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed <= 0 {
		writeError(w, r, CodeInvalidID)
		return 0, false
	}
	return parsed, true
}

type managedUserResponse struct {
	ID           int64      `json:"id"`
	Username     string     `json:"username"`
	Email        *string    `json:"email"`
	AvatarURL    *string    `json:"avatarUrl"`
	Role         string     `json:"role"`
	Status       string     `json:"status"`
	LastActiveAt *time.Time `json:"lastActiveAt"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
	Actions      []string   `json:"actions"`
}

func toManagedUserResponse(user account.ManagedUser) managedUserResponse {
	return managedUserResponse{
		ID:           user.ID,
		Username:     user.Username,
		Email:        user.Email,
		AvatarURL:    toAvatarURL(user.AvatarPath),
		Role:         user.Role,
		Status:       user.Status,
		LastActiveAt: user.LastActiveAt,
		CreatedAt:    user.CreatedAt,
		UpdatedAt:    user.UpdatedAt,
		Actions:      managedUserActionsToStrings(user.Actions),
	}
}

// managedUserActionsToStrings converts the actions to their wire strings.
func managedUserActionsToStrings(actions []account.ManagedUserAction) []string {
	values := make([]string, len(actions))
	for index, action := range actions {
		values[index] = string(action)
	}

	return values
}
