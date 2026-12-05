package auth

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cookie-bridge/server/internal/model"
)

type stubTokenStore struct {
	rec         *model.TokenRecord
	err         error
	touchErr    error
	mu          sync.Mutex
	touchedIDs  []string
	touchedDone chan struct{}
}

func (s *stubTokenStore) FindByHash(_ context.Context, tokenHash string) (*model.TokenRecord, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.rec != nil && s.rec.TokenHash == tokenHash {
		return s.rec, nil
	}
	return nil, ErrTokenNotFound
}

func (s *stubTokenStore) TouchLastUsed(_ context.Context, tokenID string) error {
	s.mu.Lock()
	s.touchedIDs = append(s.touchedIDs, tokenID)
	ch := s.touchedDone
	s.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return s.touchErr
}

func TestGenerateTokenAndHash(t *testing.T) {
	raw1, prefix1, hash1, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken error: %v", err)
	}
	raw2, _, hash2, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken error: %v", err)
	}

	if !strings.HasPrefix(raw1, TokenValuePrefix) {
		t.Fatalf("raw token %q missing prefix %q", raw1, TokenValuePrefix)
	}
	if len(prefix1) != TokenPrefixLen {
		t.Fatalf("prefix length = %d, want %d", len(prefix1), TokenPrefixLen)
	}
	if len(hash1) != 64 {
		t.Fatalf("hash length = %d, want 64", len(hash1))
	}
	if HashToken(raw1) != hash1 {
		t.Fatal("HashToken mismatch")
	}
	if raw1 == raw2 || hash1 == hash2 {
		t.Fatal("expected two generated tokens to be distinct")
	}
}

func TestExtractBearerToken(t *testing.T) {
	cases := []struct {
		header string
		want   string
		ok     bool
	}{
		{"Bearer cb_live_abc", "cb_live_abc", true},
		{"bearer   cb_live_abc  ", "cb_live_abc", true},
		{"", "", false},
		{"Basic abc", "", false},
		{"Bearer ", "", false},
		{"Bearer two parts", "", false},
		{"Bearer\ttab", "", false},
	}

	for _, tc := range cases {
		got, ok := ExtractBearerToken(tc.header)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ExtractBearerToken(%q) = (%q, %v), want (%q, %v)", tc.header, got, ok, tc.want, tc.ok)
		}
	}
}

func TestAuthenticateAndRequireScope(t *testing.T) {
	raw, _, hash, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store := &stubTokenStore{
		touchedDone: make(chan struct{}, 4),
		rec: &model.TokenRecord{
			ID:        "tok-1",
			UserID:    "pierre",
			Name:      "macbook",
			TokenHash: hash,
			Scopes:    []string{model.ScopeCookiesWrite},
		},
	}

	protected := Authenticate(store, logger)(
		RequireScope(model.ScopeCookiesWrite)(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ac, ok := FromContext(r.Context())
				if !ok || ac.UserID != "pierre" {
					t.Fatal("missing AuthContext")
				}
				w.WriteHeader(http.StatusOK)
			}),
		),
	)

	// 1. Valid request
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	rr := httptest.NewRecorder()
	protected.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	select {
	case <-store.touchedDone:
	case <-time.After(time.Second):
		t.Fatal("expected TouchLastUsed to be called asynchronously")
	}

	// 2. Missing Authorization header
	reqNoAuth := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", nil)
	rrNoAuth := httptest.NewRecorder()
	protected.ServeHTTP(rrNoAuth, reqNoAuth)
	if rrNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rrNoAuth.Code)
	}

	// 3. Wrong token
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", nil)
	reqBad.Header.Set("Authorization", "Bearer cb_live_wrong")
	rrBad := httptest.NewRecorder()
	protected.ServeHTTP(rrBad, reqBad)
	if rrBad.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rrBad.Code)
	}

	// 4. Revoked token
	now := time.Now()
	store.rec.RevokedAt = &now
	rrRevoked := httptest.NewRecorder()
	protected.ServeHTTP(rrRevoked, req)
	if rrRevoked.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for revoked token", rrRevoked.Code)
	}

	// 5. Expired token
	store.rec.RevokedAt = nil
	past := time.Now().Add(-time.Minute)
	store.rec.ExpiresAt = &past
	rrExpired := httptest.NewRecorder()
	protected.ServeHTTP(rrExpired, req)
	if rrExpired.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for expired token", rrExpired.Code)
	}

	// 6. Store failure -> 500
	store.rec.ExpiresAt = nil
	store.err = errors.New("db unreachable")
	rrErr := httptest.NewRecorder()
	protected.ServeHTTP(rrErr, req)
	if rrErr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 on store error", rrErr.Code)
	}
	store.err = nil

	// 7. Insufficient scope -> 403
	readOnlyHandler := Authenticate(store, logger)(
		RequireScope(model.ScopeCookiesRead)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})),
	)
	rrScope := httptest.NewRecorder()
	readOnlyHandler.ServeHTTP(rrScope, req)
	if rrScope.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for insufficient scope", rrScope.Code)
	}

	// 8. RequireScope without AuthContext -> 401
	bareScopeHandler := RequireScope(model.ScopeCookiesRead)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rrBare := httptest.NewRecorder()
	bareScopeHandler.ServeHTTP(rrBare, httptest.NewRequest(http.MethodGet, "/", nil))
	if rrBare.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 without AuthContext", rrBare.Code)
	}
}
