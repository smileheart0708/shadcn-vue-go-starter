package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"main/internal/auth"
	"main/internal/authorization"
)

type Middleware func(http.Handler) http.Handler

type requestAuthenticator interface {
	Authenticate(context.Context, string) (auth.Actor, error)
}

func Chain(handler http.Handler, middlewares ...Middleware) http.Handler {
	wrapped := handler
	for _, middleware := range slices.Backward(middlewares) {
		wrapped = middleware(wrapped)
	}
	return wrapped
}

// RequireAuth authenticates the bearer token and puts the actor on the request
// context. The authenticator is an interface rather than *auth.Service so the gate
// can be exercised without constructing a full auth service.
//
// Only errors that classify the token itself answer 401. Anything else is an
// infrastructure failure and must stay a 500: answering 401 makes the client discard a
// perfectly good session (and triggers a pointless refresh round-trip) every time the
// database hiccups, while hiding the real cause behind "session invalid".
func RequireAuth(authenticator requestAuthenticator) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, parseErr := bearerTokenFromHeader(r.Header.Get("Authorization"))
			if parseErr != nil {
				writeError(w, r, CodeUnauthorized, parseErr)
				return
			}
			actor, err := authenticator.Authenticate(r.Context(), token)
			if err != nil {
				switch {
				case errors.Is(err, auth.ErrInvalidToken):
					writeError(w, r, CodeInvalidToken, err)
				default:
					writeError(w, r, CodeInternalError, err)
				}
				return
			}

			next.ServeHTTP(w, r.WithContext(withActor(r.Context(), actor)))
		})
	}
}

// RequireCapability rejects the request unless the authenticated actor holds
// capability. It only enforces "may this actor perform this class of action";
// "may this actor act on this particular object" belongs to the owning domain.
func RequireCapability(capability authorization.Capability) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			actor, ok := actorFromContext(r.Context())
			if !ok {
				writeError(w, r, CodeUnauthorized)
				return
			}

			if actor.Authorization.Allows(capability) {
				next.ServeHTTP(w, r)
				return
			}

			// The cause is logged, never returned: the client keeps the generic
			// forbidden message so policy details do not leak.
			writeError(w, r, CodeForbidden, fmt.Errorf(
				"capability %q not granted to user %d with role %q",
				capability, actor.User.ID, actor.User.Role,
			))
		})
	}
}

var errMissingBearerToken = errors.New("missing bearer token")

func bearerTokenFromHeader(header string) (string, error) {
	if header == "" {
		return "", errMissingBearerToken
	}

	prefix, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(prefix, "Bearer") {
		return "", errMissingBearerToken
	}

	token = strings.TrimSpace(token)
	if token == "" {
		return "", errMissingBearerToken
	}
	return token, nil
}

type contextKey struct{}

var actorContextKey contextKey

func withActor(ctx context.Context, actor auth.Actor) context.Context {
	return context.WithValue(ctx, actorContextKey, actor)
}

func actorFromContext(ctx context.Context) (auth.Actor, bool) {
	actor, ok := ctx.Value(actorContextKey).(auth.Actor)
	return actor, ok
}

// requireActor returns the actor RequireAuth put on the request context.
//
// The middleware already rejects unauthenticated requests, so the `false` branch only
// fires for a route registered without it. Keeping the check here instead of copying it
// into every handler means a forgotten middleware fails closed with the same 401
// everywhere, and the defensive branch cannot drift between endpoints.
func requireActor(w http.ResponseWriter, r *http.Request) (auth.Actor, bool) {
	actor, ok := actorFromContext(r.Context())
	if !ok {
		writeError(w, r, CodeUnauthorized)
	}
	return actor, ok
}
