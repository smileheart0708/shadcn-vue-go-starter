package main

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"

	"main/internal/account"
	"main/internal/auth"
	"main/internal/avatar"
	"main/internal/config"
	"main/internal/database"
	"main/internal/httpapi"
	"main/internal/installation"
	"main/internal/logging"
)

func newApplication(ctx context.Context, cfg config.Config, dataDir string, assets fs.FS, logger *slog.Logger, stream *logging.Stream) (http.Handler, *installation.Service, error) {
	dispatcher := httpapi.NewDispatcher()
	avatars := avatar.New(dataDir)
	install, err := installation.New(ctx, installation.Options{
		DataDir:        dataDir,
		SelectionStore: database.NewSelectionStore(dataDir),
		PrepareRuntime: func(ctx context.Context, runtime *database.Runtime) (func(context.Context), error) {
			key, err := auth.ResolveJWTSecret(ctx, runtime.Store, cfg.JWTSecret)
			if err != nil {
				return nil, fmt.Errorf("resolve JWT secret: %w", err)
			}
			accounts := account.NewService(runtime.Store, avatars)
			sessions := auth.NewService(auth.Options{
				Secret: []byte(key), TTL: cfg.JWTTTL,
				RefreshIdleTTL: cfg.RefreshIdleTTL, RefreshAbsoluteTTL: cfg.RefreshAbsoluteTTL,
			}, runtime.Store)
			handler := httpapi.NewInstalledAPI(httpapi.InstalledOptions{
				Auth: sessions, Accounts: accounts, Avatars: avatars,
				Logger: logger, LogStream: stream,
				Cookie: httpapi.NewRefreshCookie(cfg.RefreshCookieName, []byte(key), sessions.RefreshLifetime()),
			})
			return func(publishCtx context.Context) {
				// Reconciliation must finish before an upload can create an unreferenced file.
				reconcileAvatars(publishCtx, runtime, avatars, logger)
				dispatcher.Publish(handler)
			}, nil
		},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("initialize installation: %w", err)
	}
	return httpapi.NewHandler(assets, install, dispatcher, logger, cfg.APIRequestLogEnabled), install, nil
}

// reconcileAvatars deletes avatar files no user row references. Callers must run it
// before the upload route is published; see avatar.Store.Reconcile for why.
func reconcileAvatars(ctx context.Context, runtime *database.Runtime, avatars *avatar.Store, logger *slog.Logger) {
	removed, err := avatars.Reconcile(ctx, runtime.Store.ListAvatarPaths)
	if err != nil {
		logger.Warn("avatar reconciliation incomplete", "removed", removed, "error", err)
	} else if removed > 0 {
		logger.Info("removed orphaned avatar files", "count", removed)
	}
}
