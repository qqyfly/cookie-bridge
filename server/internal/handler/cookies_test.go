package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type stubCookieReader struct {
	getResp  *model.GetCookiesResponse
	listResp *model.ListSyncedSitesResponse
	err      error
	lastReq  model.GetCookiesRequest
}

func (s *stubCookieReader) GetCookies(_ context.Context, _ *model.AuthContext, req model.GetCookiesRequest) (*model.GetCookiesResponse, error) {
	s.lastReq = req
	if s.err != nil {
		return nil, s.err
	}
	return s.getResp, nil
}

func (s *stubCookieReader) ListSites(_ context.Context, _ *model.AuthContext) (*model.ListSyncedSitesResponse, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.listResp, nil
}

func TestGetCookiesHandler(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authCtx := &model.AuthContext{
		TokenID: "tok-read",
		UserID:  "pierre",
		Scopes:  []string{model.ScopeCookiesRead},
	}

	t.Run("missing auth context", func(t *testing.T) {
		h := NewGetCookiesHandler(&stubCookieReader{}, logger)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/cookies?site_domain=example.com", nil))
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rr.Code)
		}
	})

	t.Run("invalid include_expired boolean", func(t *testing.T) {
		h := NewGetCookiesHandler(&stubCookieReader{}, logger)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/cookies?site_domain=example.com&include_expired=maybe", nil)
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rr.Code)
		}
	})

	t.Run("valid response with no-store header", func(t *testing.T) {
		reader := &stubCookieReader{
			getResp: &model.GetCookiesResponse{
				UserID:         "pierre",
				SiteDomain:     "example.com",
				ClientID:       "550e8400-e29b-41d4-a716-446655440000",
				ClientName:     "macbook-chrome",
				CookieCount:    1,
				CookieHeader:   "sid=abc",
				Cookies:        []model.NormalizedCookie{{Name: "sid", Value: "abc", Domain: ".example.com", Path: "/", SameSite: "lax", IsSession: true}},
				ServerSyncedAt: time.Now().UTC(),
			},
		}
		h := NewGetCookiesHandler(reader, logger)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/cookies?site_domain=example.com&client_id=550e8400-e29b-41d4-a716-446655440000&include_expired=true", nil)
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		if cc := rr.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", cc)
		}
		if !reader.lastReq.IncludeExpired || reader.lastReq.SiteDomain != "example.com" || reader.lastReq.ClientID != "550e8400-e29b-41d4-a716-446655440000" {
			t.Fatalf("unexpected parsed query: %+v", reader.lastReq)
		}
		var got model.GetCookiesResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.CookieHeader != "sid=abc" || len(got.Cookies) != 1 {
			t.Fatalf("unexpected response body: %+v", got)
		}
	})

	cases := []struct {
		name     string
		err      error
		wantCode int
	}{
		{name: "validation error", err: fmt.Errorf("%w: bad", service.ErrValidation), wantCode: http.StatusBadRequest},
		{name: "site forbidden", err: service.ErrSiteForbidden, wantCode: http.StatusForbidden},
		{name: "not found", err: service.ErrCookiesNotFound, wantCode: http.StatusNotFound},
		{name: "unexpected error", err: errors.New("db down"), wantCode: http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := NewGetCookiesHandler(&stubCookieReader{err: tc.err}, logger)
			req := httptest.NewRequest(http.MethodGet, "/api/v1/cookies?site_domain=example.com", nil)
			req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d", rr.Code, tc.wantCode)
			}
		})
	}
}

func TestListSitesHandler(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	authCtx := &model.AuthContext{
		TokenID: "tok-read",
		UserID:  "pierre",
		Scopes:  []string{model.ScopeCookiesRead},
	}

	t.Run("missing auth context", func(t *testing.T) {
		h := NewListSitesHandler(&stubCookieReader{}, logger)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/cookies/sites", nil))
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rr.Code)
		}
	})

	t.Run("valid response", func(t *testing.T) {
		h := NewListSitesHandler(&stubCookieReader{
			listResp: &model.ListSyncedSitesResponse{
				UserID: "pierre",
				Sites: []model.SyncedSiteSummary{
					{SiteDomain: "example.com", ClientID: "c1", ClientName: "Chrome", CookieCount: 2, ServerSyncedAt: time.Now().UTC()},
				},
			},
		}, logger)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/cookies/sites", nil)
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK || rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d cache=%q", rr.Code, rr.Header().Get("Cache-Control"))
		}
		var got model.ListSyncedSitesResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.UserID != "pierre" || len(got.Sites) != 1 || got.Sites[0].SiteDomain != "example.com" {
			t.Fatalf("unexpected response: %+v", got)
		}
	})

	t.Run("internal error mapped to 500", func(t *testing.T) {
		h := NewListSitesHandler(&stubCookieReader{err: errors.New("pg down")}, logger)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/cookies/sites", nil)
		req = req.WithContext(auth.WithAuthContext(req.Context(), authCtx))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rr.Code)
		}
	})
}
