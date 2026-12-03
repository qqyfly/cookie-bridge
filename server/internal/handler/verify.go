package handler

import (
	"net/http"

	"github.com/cookie-bridge/server/internal/auth"
	"github.com/cookie-bridge/server/internal/model"
)

// VerifyHandler serves GET /api/v1/auth/verify for extension connection checks.
type VerifyHandler struct{}

// NewVerifyHandler constructs a VerifyHandler.
func NewVerifyHandler() *VerifyHandler {
	return &VerifyHandler{}
}

func (h *VerifyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ac, ok := auth.FromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	WriteJSON(w, http.StatusOK, model.VerifyAuthResponse{
		Authenticated: true,
		UserID:        ac.UserID,
		TokenID:       ac.TokenID,
		TokenName:     ac.TokenName,
		Scopes:        ac.Scopes,
		AllowedSites:  ac.AllowedSites,
	})
}
