package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/cookie-bridge/server/internal/auth"
	"github.com/cookie-bridge/server/internal/model"
	"github.com/cookie-bridge/server/internal/service"
)

// CookieReader serves read queries for scraper/automation consumers.
type CookieReader interface {
	GetCookies(ctx context.Context, authCtx *model.AuthContext, req model.GetCookiesRequest) (*model.GetCookiesResponse, error)
	ListSites(ctx context.Context, authCtx *model.AuthContext) (*model.ListSyncedSitesResponse, error)
}

// GetCookiesHandler serves GET /api/v1/cookies.
type GetCookiesHandler struct {
	reader CookieReader
	logger *slog.Logger
}

// NewGetCookiesHandler constructs a GetCookiesHandler.
func NewGetCookiesHandler(reader CookieReader, logger *slog.Logger) *GetCookiesHandler {
	return &GetCookiesHandler{
		reader: reader,
		logger: logger,
	}
}

func (h *GetCookiesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ac, ok := auth.FromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	q := r.URL.Query()
	includeExpired := false
	if rawExp := strings.TrimSpace(q.Get("include_expired")); rawExp != "" {
		parsed, err := strconv.ParseBool(rawExp)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "validation_error", "include_expired must be a boolean")
			return
		}
		includeExpired = parsed
	}

	req := model.GetCookiesRequest{
		SiteDomain:     q.Get("site_domain"),
		ClientID:       q.Get("client_id"),
		IncludeExpired: includeExpired,
	}

	resp, err := h.reader.GetCookies(r.Context(), ac, req)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrValidation):
			WriteError(w, http.StatusBadRequest, "validation_error", err.Error())
		case errors.Is(err, service.ErrSiteForbidden):
			WriteError(w, http.StatusForbidden, "site_forbidden", err.Error())
		case errors.Is(err, service.ErrCookiesNotFound):
			WriteError(w, http.StatusNotFound, "cookies_not_found", err.Error())
		default:
			h.logger.Error("cookie read failed",
				"user_id", ac.UserID,
				"site_domain", req.SiteDomain,
				"error", err,
			)
			WriteError(w, http.StatusInternalServerError, "internal_error", "failed to load cookie snapshot")
		}
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, resp)
}

// ListSitesHandler serves GET /api/v1/cookies/sites.
type ListSitesHandler struct {
	reader CookieReader
	logger *slog.Logger
}

// NewListSitesHandler constructs a ListSitesHandler.
func NewListSitesHandler(reader CookieReader, logger *slog.Logger) *ListSitesHandler {
	return &ListSitesHandler{
		reader: reader,
		logger: logger,
	}
}

func (h *ListSitesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ac, ok := auth.FromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	resp, err := h.reader.ListSites(r.Context(), ac)
	if err != nil {
		if errors.Is(err, service.ErrValidation) {
			WriteError(w, http.StatusBadRequest, "validation_error", err.Error())
			return
		}
		h.logger.Error("list synced sites failed",
			"user_id", ac.UserID,
			"error", err,
		)
		WriteError(w, http.StatusInternalServerError, "internal_error", "failed to list synced sites")
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusOK, resp)
}
