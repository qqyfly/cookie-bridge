package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/cookie-bridge/server/internal/auth"
	"github.com/cookie-bridge/server/internal/model"
	"github.com/cookie-bridge/server/internal/service"
)

// CookieSyncer processes validated cookie snapshot sync requests.
type CookieSyncer interface {
	Sync(ctx context.Context, authCtx *model.AuthContext, userAgent string, req model.SyncCookiesRequest) (*model.SyncCookiesResponse, error)
}

// SyncHandler serves POST /api/v1/sync/cookies.
type SyncHandler struct {
	syncer       CookieSyncer
	maxBodyBytes int64
	logger       *slog.Logger
}

// NewSyncHandler constructs a SyncHandler.
func NewSyncHandler(syncer CookieSyncer, maxBodyBytes int64, logger *slog.Logger) *SyncHandler {
	return &SyncHandler{
		syncer:       syncer,
		maxBodyBytes: maxBodyBytes,
		logger:       logger,
	}
}

func (h *SyncHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ac, ok := auth.FromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, h.maxBodyBytes)
	defer r.Body.Close()

	var req model.SyncCookiesRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			WriteError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum allowed size")
			return
		}
		if errors.Is(err, io.EOF) {
			WriteError(w, http.StatusBadRequest, "invalid_json", "request body must not be empty")
			return
		}
		WriteError(w, http.StatusBadRequest, "invalid_json", "malformed JSON request body")
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		WriteError(w, http.StatusBadRequest, "invalid_json", "request body must contain a single JSON object")
		return
	}

	resp, err := h.syncer.Sync(r.Context(), ac, r.UserAgent(), req)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrValidation):
			WriteError(w, http.StatusBadRequest, "validation_error", err.Error())
		case errors.Is(err, service.ErrSiteForbidden):
			WriteError(w, http.StatusForbidden, "site_forbidden", err.Error())
		default:
			h.logger.Error("cookie sync failed",
				"user_id", ac.UserID,
				"site_domain", req.SiteDomain,
				"error", err,
			)
			WriteError(w, http.StatusInternalServerError, "internal_error", "failed to persist cookie snapshot")
		}
		return
	}

	WriteJSON(w, http.StatusOK, resp)
}
