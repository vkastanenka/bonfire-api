package httpio

import (
	"net/http"
	"strings"

	"bonfire-api/internal/appctx"
	"bonfire-api/internal/errs"
	"bonfire-api/internal/token"
)

// RequireAuth returns a middleware that validates a Bearer access token and injects claims into the request context.
func RequireAuth(t *token.Provider) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if authHeader == "" {
				respondError(w, r,
					errs.Unauthenticated("Missing authorization header.").
						Reason("AUTH_HEADER_MISSING"),
				)
				return
			}

			bearerPrefix := "bearer "
			if len(authHeader) < len(bearerPrefix) || !strings.EqualFold(authHeader[:len(bearerPrefix)], bearerPrefix) {
				respondError(w, r,
					errs.Unauthenticated("Invalid authorization header format.").
						Reason("AUTH_HEADER_INVALID"),
				)
				return
			}

			tokenStr := strings.TrimSpace(authHeader[len(bearerPrefix):])
			if tokenStr == "" {
				respondError(w, r,
					errs.Unauthenticated("Invalid authorization header format.").
						Reason("AUTH_HEADER_INVALID"),
				)
				return
			}

			claims, err := t.VerifyAccess(tokenStr)
			if err != nil {
				respondError(w, r, err)
				return
			}

			ctx := appctx.WithClaims(r.Context(), claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
