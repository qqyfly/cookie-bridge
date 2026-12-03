package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/cookie-bridge/server/internal/model"
)

// ErrTokenNotFound indicates no matching active token exists.
var ErrTokenNotFound = errors.New("token not found")

type contextKey struct{}

// TokenStore abstracts token lookup and usage tracking for the auth middleware.
type TokenStore interface {
	FindByHash(ctx context.Context, tokenHash string) (*model.TokenRecord, error)
	TouchLastUsed(ctx context.Context, tokenID string) error
}

// WithAuthContext stores an AuthContext in ctx.
func WithAuthContext(ctx context.Context, ac *model.AuthContext) context.Context {
	return context.WithValue(ctx, contextKey{}, ac)
}

// FromContext retrieves the AuthContext attached by the auth middleware.
func FromContext(ctx context.Context) (*model.AuthContext, bool) {
	ac, ok := ctx.Value(contextKey{}).(*model.AuthContext)
	return ac, ok && ac != nil
}

// Authenticate returns an HTTP middleware that validates Bearer tokens against TokenStore.
func Authenticate(store TokenStore, logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rawToken, ok := ExtractBearerToken(r.Header.Get("Authorization"))
			if !ok {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized", "missing or malformed bearer token")
				return
			}

			tokenHash := HashToken(rawToken)
			rec, err := store.FindByHash(r.Context(), tokenHash)
			if err != nil {
				if errors.Is(err, ErrTokenNotFound) {
					writeJSONError(w, http.StatusUnauthorized, "unauthorized", "invalid api token")
					return
				}
				logger.Error("failed to lookup api token", "error", err)
				writeJSONError(w, http.StatusInternalServerError, "internal_error", "authentication lookup failed")
				return
			}

			if rec.RevokedAt != nil {
				writeJSONError(w, http.StatusUnauthorized, "token_revoked", "api token has been revoked")
				return
			}
			if rec.ExpiresAt != nil && !rec.ExpiresAt.After(time.Now()) {
				writeJSONError(w, http.StatusUnauthorized, "token_expired", "api token has expired")
				return
			}

			// Best-effort non-blocking usage timestamp update (only throttled in SQL).
			go func(id string) {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if touchErr := store.TouchLastUsed(ctx, id); touchErr != nil {
					logger.Warn("failed to update token last_used_at", "token_id", id, "error", touchErr)
				}
			}(rec.ID)

			ac := &model.AuthContext{
				TokenID:      rec.ID,
				UserID:       rec.UserID,
				TokenName:    rec.Name,
				Scopes:       rec.Scopes,
				AllowedSites: rec.AllowedSites,
			}
			next.ServeHTTP(w, r.WithContext(WithAuthContext(r.Context(), ac)))
		})
	}
}

// RequireScope ensures the authenticated token carries the required scope.
func RequireScope(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ac, ok := FromContext(r.Context())
			if !ok {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
				return
			}
			if !ac.HasScope(scope) {
				writeJSONError(w, http.StatusForbidden, "insufficient_scope", "token lacks required scope: "+scope)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":   code,
		"message": message,
	})
}
