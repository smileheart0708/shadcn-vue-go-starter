package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"

	"github.com/go-chi/chi/v5"
	"main/internal/authorization"
	"main/internal/avatar"
)

// maxAvatarUploadBodySize leaves room for multipart framing on top of the file limit
// the avatar store enforces.
const maxAvatarUploadBodySize = avatar.MaxFileSizeBytes + (1 << 20)

// Immutable: Save never reuses a name, so the bytes behind an avatar URL never change.
const avatarCacheControl = "public, max-age=31536000, immutable"

type updateProfileRequest struct {
	Username string  `json:"username"`
	Email    *string `json:"email"`
}

type changePasswordRequest struct {
	CurrentPassword string `json:"currentPassword"`
	NewPassword     string `json:"newPassword"`
}

type deleteAccountResponse struct {
	Deleted bool `json:"deleted"`
}

func (api *API) updateProfileHandler(w http.ResponseWriter, r *http.Request) {
	actor, ok := api.requireActor(w, r)
	if !ok {
		return
	}

	var payload updateProfileRequest
	if err := decodeJSON(r.Context(), w, r, &payload); err != nil {
		writeError(w, r, CodeInvalidRequest, err)
		return
	}

	updated, err := api.identities.UpdateProfile(r.Context(), actor.User.ID, payload.Username, payload.Email)
	if err != nil {
		writeOwnAccountError(w, r, err)
		return
	}

	viewer, err := api.auth.BuildViewer(r.Context(), updated.ID)
	if err != nil {
		writeError(w, r, CodeInternalError, err)
		return
	}
	writeSuccessJSON(w, http.StatusOK, api.toViewerResponse(viewer))
}

func (api *API) updateAvatarHandler(w http.ResponseWriter, r *http.Request) {
	actor, ok := api.requireActor(w, r)
	if !ok {
		return
	}

	data, err := api.readAvatarUpload(r.Context(), w, r)
	if err != nil {
		writeAvatarUploadError(w, r, err)
		return
	}

	avatarFileName, err := api.avatars.Save(data)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}

	updated, err := api.identities.UpdateAvatar(r.Context(), actor.User.ID, &avatarFileName)
	if err != nil {
		// The row write failed, so the file just written has no owner.
		api.removeAvatarFile(r.Context(), avatarFileName, "rollback_avatar_upload", actor.User.ID)
		writeOwnAccountError(w, r, err)
		return
	}

	if actor.User.AvatarPath != nil {
		api.removeAvatarFile(r.Context(), *actor.User.AvatarPath, "replace_previous_avatar", actor.User.ID)
	}

	viewer, err := api.auth.BuildViewer(r.Context(), updated.ID)
	if err != nil {
		writeError(w, r, CodeInternalError, err)
		return
	}
	writeSuccessJSON(w, http.StatusOK, api.toViewerResponse(viewer))
}

// readAvatarUpload returns the uploaded bytes. Only the shape of the request is judged
// here; what counts as a valid image is the avatar store's decision.
func (api *API) readAvatarUpload(ctx context.Context, w http.ResponseWriter, r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAvatarUploadBodySize)

	file, _, err := r.FormFile("avatar")
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			api.loggerOrDefault().WarnContext(ctx, "failed to close avatar upload file", "error", closeErr)
		}
	}()

	// Read one byte past the limit so the store reports ErrTooLarge instead of accepting
	// a silently truncated image.
	return io.ReadAll(io.LimitReader(file, avatar.MaxFileSizeBytes+1))
}

// writeAvatarUploadError classifies the multipart mechanics. Rejections that come from
// the avatar store go through writeDomainError instead: the two layers own separate
// vocabularies on purpose.
func writeAvatarUploadError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, http.ErrMissingFile):
		writeError(w, r, CodeAvatarRequired, err)
	case errors.As(err, new(*http.MaxBytesError)):
		// MaxBytesReader reports overflow as *http.MaxBytesError; matching its text
		// would turn a 413 back into a 500 on any wording change.
		writeError(w, r, CodeAvatarTooLarge, err)
	case errors.Is(err, http.ErrNotMultipart):
		// A non-multipart body is a client mistake, not a server failure.
		writeError(w, r, CodeInvalidRequest, err)
	default:
		writeError(w, r, CodeInternalError, err)
	}
}

func (api *API) changePasswordHandler(w http.ResponseWriter, r *http.Request) {
	actor, ok := api.requireActor(w, r)
	if !ok {
		return
	}

	var payload changePasswordRequest
	if err := decodeJSON(r.Context(), w, r, &payload); err != nil {
		writeError(w, r, CodeInvalidRequest, err)
		return
	}

	if err := api.auth.ChangePassword(r.Context(), actor, payload.CurrentPassword, payload.NewPassword); err != nil {
		writeOwnAccountError(w, r, err)
		return
	}

	api.auth.ClearRefreshCookie(w, r)
	writeSuccessJSON(w, http.StatusOK, passwordChangedResponse{PasswordChanged: true})
}

func (api *API) deleteAccountHandler(w http.ResponseWriter, r *http.Request) {
	actor, ok := api.requireActor(w, r)
	if !ok {
		return
	}
	// Deliberately checked here instead of via RequireCapability middleware:
	// account.delete_self is derived from account_policies at request time, and a
	// denial must surface CodeAccountDeleteForbidden rather than a generic 403 so
	// the UI can explain which policy is off. Do not "unify" this into the
	// middleware without keeping both behaviours.
	if !api.authorization.HasCapability(actor.Authorization.Capabilities, authorization.CapabilityAccountDeleteSelf) {
		writeError(w, r, CodeAccountDeleteForbidden)
		return
	}

	if err := api.identities.DeleteUser(r.Context(), actor.User.ID); err != nil {
		// The row disappeared between the capability check and the delete: the session
		// lost its user either way.
		writeOwnAccountError(w, r, err)
		return
	}

	if actor.User.AvatarPath != nil {
		api.removeAvatarFile(r.Context(), *actor.User.AvatarPath, "delete_account_avatar_cleanup", actor.User.ID)
	}

	api.auth.ClearRefreshCookie(w, r)
	writeSuccessJSON(w, http.StatusOK, deleteAccountResponse{Deleted: true})
}

func (api *API) avatarHandler(w http.ResponseWriter, r *http.Request) {
	fullPath, err := api.avatars.Path(chi.URLParam(r, "filename"))
	if err != nil {
		http.NotFound(w, r)
		return
	}

	// Open before setting the cache headers: a missing file must answer 404 without
	// the immutable directive, or a deleted avatar would stay pinned in caches for a
	// year.
	// shortcut: gosec's taint analysis cannot see avatar.Store.Path's validation,
	// so the directive below has to stay; drop it once the file is opened through an
	// avatar.Store method the analyzer can follow.
	file, err := os.Open(fullPath) //nolint:gosec // avatar.Store.Path only accepts bare file names, so fullPath cannot leave its directory
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		writeError(w, r, CodeInternalError, err)
		return
	}
	defer func(ctx context.Context) {
		if closeErr := file.Close(); closeErr != nil {
			api.loggerOrDefault().WarnContext(ctx, "failed to close avatar file", "error", closeErr)
		}
	}(r.Context())

	info, err := file.Stat()
	if err != nil {
		writeError(w, r, CodeInternalError, err)
		return
	}
	// Path validates the name only; never serve a directory or special file.
	if !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Cache-Control", avatarCacheControl)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}

// removeAvatarFile is best-effort: on delete and replace the row no longer references
// the file, and on rollback the upload already failed, so an unlink error is logged
// instead of turning into another failure. The next reconciliation collects whatever
// is left behind.
// shortcut: reconciliation only runs before the upload route is published, retry here
// if that backstop is removed.
func (api *API) removeAvatarFile(ctx context.Context, storedName string, reason string, userID int64) {
	if storedName == "" {
		return
	}

	if err := api.avatars.Remove(storedName); err != nil {
		api.loggerOrDefault().WarnContext(ctx, "failed to remove avatar file", "reason", reason, "user_id", userID, "error", err)
	}
}

func (api *API) loggerOrDefault() *slog.Logger {
	if api != nil && api.logger != nil {
		return api.logger
	}
	return slog.Default()
}
