package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/verify", nil)
	ctx := auth.WithAuthContext(req.Context(), &model.AuthContext{
		TokenID:   "tok-123",
		UserID:    "pierre",
		TokenName: "mac",
		Scopes:    []string{model.ScopeCookiesWrite},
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
	if !got.Authenticated || got.UserID != "pierre" || got.TokenID != "tok-123" {
		t.Fatalf("unexpected verify response: %+v", got)
	}
}

func TestSyncHandlerResponses(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authCtx := &model.AuthContext{
		TokenID: "tok-123",
		UserID:  "pierre",
		Scopes:  []string{model.ScopeCookiesWrite},
	}

	// 1. Valid request
	okHandler := NewSyncHandler(&stubCookieSyncer{
		resp: &model.SyncCookiesResponse{
			Status:         "synced",
			SiteDomain:     "example.com",
			ClientID:       "550e8400-e29b-41d4-a716-446655440000",
			CookieCount:    1,
			ContentHash:    "abc",
			ServerSyncedAt: time.Now().UTC(),
		},
	}, 1024, logger)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(`{"client_id":"550e8400-e29b-41d4-a716-446655440000","site_domain":"example.com","cookies":[]}`))
	req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
	rr := httptest.NewRecorder()
	okHandler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}

	// 2. Malformed JSON
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(`{invalid`))
	reqBad = reqBad.WithContext(auth.WithAuthContext(reqBad.Context(), authCtx))
	rrBad := httptest.NewRecorder()
	okHandler.ServeHTTP(rrBad, reqBad)
	if rrBad.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rrBad.Code)
	}

	// 3. Site forbidden mapped to 403
	forbiddenHandler := NewSyncHandler(&stubCookieSyncer{
		err: service.ErrSiteForbidden,
	}, 1024, logger)
	reqForb := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", bytes.NewBufferString(`{"client_id":"550e8400-e29b-41d4-a716-446655440000","site_domain":"blocked.com","cookies":[]}`))
	reqForb = reqForb.WithContext(auth.WithAuthContext(reqForb.Context(), authCtx))
	rrForb := httptest.NewRecorder()
	forbiddenHandler.ServeHTTP(rrForb, reqForb)
	if rrForb.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rrForb.Code)
	}
}
