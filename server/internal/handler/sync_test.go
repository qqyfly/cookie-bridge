package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cookie-bridge/server/internal/auth"
	"github.com/cookie-bridge/server/internal/model"
	"github.com/cookie-bridge/server/internal/service"
)

type stubCookieSyncer struct {
	err  error
	resp *model.SyncCookiesResponse
}

func (s *stubCookieSyncer) Sync(_ context.Context, _ *model.AuthContext, _ string, _ model.SyncCookiesRequest) (*model.SyncCookiesResponse, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.resp, nil
}

func TestVerifyHandler(t *testing.T) {
	h := NewVerifyHandler()

	t.Run("missing auth context", func(t *testing.T) {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/auth/verify", nil))
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rr.Code)
		}
	})

	t.Run("authenticated", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/verify", nil)
		ctx := auth.WithAuthContext(req.Context(), &model.AuthContext{
			TokenID:      "tok-123",
			UserID:       "pierre",
			TokenName:    "mac",
			Scopes:       []string{model.ScopeCookiesWrite},
			AllowedSites: []string{"example.com"},
		})
		req = req.WithContext(ctx)

		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		var got model.VerifyAuthResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if !got.Authenticated || got.UserID != "pierre" || got.TokenID != "tok-123" || len(got.AllowedSites) != 1 {
			t.Fatalf("unexpected verify response: %+v", got)
		}
	})
}

func TestSyncHandlerResponses(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authCtx := &model.AuthContext{
		TokenID: "tok-123",
		UserID:  "pierre",
		Scopes:  []string{model.ScopeCookiesWrite},
	}

	okHandler := NewSyncHandler(&stubCookieSyncer{
		resp: &model.SyncCookiesResponse{
			Status:         "synced",
			SiteDomain:     "example.com",
			ClientID:       "550e8400-e29b-41d4-a716-446655440000",
			CookieCount:    1,
			ContentHash:    "abc",
			ServerSyncedAt: time.Now().UTC(),
		},
	}, 256, logger)

	t.Run("missing auth context", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(`{}`))
		rr := httptest.NewRecorder()
		okHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rr.Code)
		}
	})

	t.Run("valid request", func(t *testing.T) {
		body := `{"client_id":"550e8400-e29b-41d4-a716-446655440000","site_domain":"example.com","cookies":[]}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(body))
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		okHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
	})

	t.Run("empty body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBuffer(nil))
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		okHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rr.Code)
		}
	})

	t.Run("malformed JSON", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(`{invalid`))
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		okHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rr.Code)
		}
	})

	t.Run("trailing JSON object rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(`{"site_domain":"a.com"}{"extra":1}`))
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		okHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rr.Code)
		}
	})

	t.Run("payload too large", func(t *testing.T) {
		oversized := `{"site_domain":"` + strings.Repeat("a", 300) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(oversized))
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		okHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", rr.Code)
		}
	})

	t.Run("validation error mapped to 400", func(t *testing.T) {
		h := NewSyncHandler(&stubCookieSyncer{
			err: fmt.Errorf("%w: bad input", service.ErrValidation),
		}, 1024, logger)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(`{}`))
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rr.Code)
		}
	})

	t.Run("site forbidden mapped to 403", func(t *testing.T) {
		h := NewSyncHandler(&stubCookieSyncer{
			err: service.ErrSiteForbidden,
		}, 1024, logger)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(`{"client_id":"550e8400-e29b-41d4-a716-446655440000","site_domain":"blocked.com","cookies":[]}`))
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rr.Code)
		}
	})

	t.Run("unexpected error mapped to 500", func(t *testing.T) {
		h := NewSyncHandler(&stubCookieSyncer{
			err: errors.New("pg down"),
		}, 1024, logger)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(`{"client_id":"550e8400-e29b-41d4-a716-446655440000","site_domain":"example.com","cookies":[]}`))
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rr.Code)
		}
	})
}
