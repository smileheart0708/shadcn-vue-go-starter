package httpapi

import (
	"net/http"
	"time"

	"main/internal/installation"
)

type installHandler struct{ service *installation.Service }
type installSetupRequest struct {
	Username string                  `json:"username"`
	Password string                  `json:"password"`
	Database *installDatabaseRequest `json:"database"`
}

type installDatabaseRequest struct {
	Driver     string                    `json:"driver"`
	PostgreSQL *installPostgreSQLRequest `json:"postgresql"`
}

type installPostgreSQLRequest struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	Username string `json:"username"`
	Password string `json:"password"`
	SSLMode  string `json:"sslMode"`
}

type installStateResponse struct {
	Phase          string     `json:"phase"`
	DatabaseDriver *string    `json:"databaseDriver"`
	OwnerUserID    *int64     `json:"ownerUserId"`
	CompletedAt    *time.Time `json:"completedAt"`
}

func (h installHandler) installStateHandler(w http.ResponseWriter, r *http.Request) {
	writeSuccessJSON(w, http.StatusOK, toInstallStateResponse(h.service.State()))
}

func (h installHandler) installSetupHandler(w http.ResponseWriter, r *http.Request) {
	var payload installSetupRequest
	if err := decodeJSON(r.Context(), w, r, &payload); err != nil {
		writeError(w, r, CodeInvalidRequest, err)
		return
	}
	state, err := h.service.Complete(r.Context(), installation.CompleteInput{
		Username: payload.Username,
		Password: payload.Password,
		Database: toInstallationDatabase(payload.Database),
	})
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	writeSuccessJSON(w, http.StatusCreated, toInstallStateResponse(state))
}

func toInstallStateResponse(state installation.State) installStateResponse {
	var databaseDriver *string
	if state.DatabaseDriver != "" {
		driver := state.DatabaseDriver
		databaseDriver = &driver
	}
	return installStateResponse{
		Phase:          string(state.Phase),
		DatabaseDriver: databaseDriver,
		OwnerUserID:    state.OwnerUserID,
		CompletedAt:    state.CompletedAt,
	}
}

func toInstallationDatabase(input *installDatabaseRequest) *installation.DatabaseInput {
	if input == nil {
		return nil
	}
	databaseInput := &installation.DatabaseInput{Driver: input.Driver}
	if input.PostgreSQL != nil {
		databaseInput.PostgreSQL = &installation.PostgreSQLConfig{
			Host:     input.PostgreSQL.Host,
			Port:     input.PostgreSQL.Port,
			Database: input.PostgreSQL.Database,
			Username: input.PostgreSQL.Username,
			Password: input.PostgreSQL.Password,
			SSLMode:  input.PostgreSQL.SSLMode,
		}
	}
	return databaseInput
}
