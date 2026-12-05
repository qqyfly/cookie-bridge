package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cookie-bridge/server/internal/model"
)

type stubCookieReadStore struct {
	snap  *model.StoredSiteSnapshot
	sites []model.SyncedSiteSummary
	err   error

	lastUserID     string
	lastSiteDomain string
	lastClientID   string
}

func (s *stubCookieReadStore) GetLatestSiteCookies(_ context.Context, userID, siteDomain, clientID string) (*model.StoredSiteSnapshot, error) {
	s.lastUserID = userID
	s.lastSiteDomain = siteDomain
	s.lastClientID = clientID
	if s.err != nil {
		return nil, s.err
	}
	if s.snap == nil {
		return nil, model.ErrSnapshotNotFound
	}
	return s.snap, nil
}

func (s *stubCookieReadStore) ListUserSyncedSites(_ context.Context, userID string) ([]model.SyncedSiteSummary, error) {
	s.lastUserID = userID
	if s.err != nil {
		return nil, s.err
	}
	return s.sites, nil
}

func TestCookieReadServiceValidationAndAuthorization(t *testing.T) {
	store := &stubCookieReadStore{}
	svc := NewCookieReadService(store)

	authCtx := &model.AuthContext{
		UserID:       "pierre",
		AllowedSites: []string{"example.com"},
	}

	if _, err := svc.GetCookies(context.Background(), nil, model.GetCookiesRequest{SiteDomain: "example.com"}); !errors.Is(err, ErrValidation) {
		t.Fatalf("nil authCtx: got %v, want ErrValidation", err)
	}
	if _, err := svc.GetCookies(context.Background(), authCtx, model.GetCookiesRequest{SiteDomain: ""}); !errors.Is(err, ErrValidation) {
		t.Fatalf("empty site_domain: got %v, want ErrValidation", err)
	}
	if _, err := svc.GetCookies(context.Background(), authCtx, model.GetCookiesRequest{SiteDomain: "https://example.com"}); !errors.Is(err, ErrValidation) {
		t.Fatalf("scheme in site_domain: got %v, want ErrValidation", err)
	}
	if _, err := svc.GetCookies(context.Background(), authCtx, model.GetCookiesRequest{
		SiteDomain: "example.com",
		ClientID:   "not-a-uuid",
	}); !errors.Is(err, ErrValidation) {
		t.Fatalf("invalid client_id: got %v, want ErrValidation", err)
	}
	if _, err := svc.GetCookies(context.Background(), authCtx, model.GetCookiesRequest{SiteDomain: "other.com"}); !errors.Is(err, ErrSiteForbidden) {
		t.Fatalf("forbidden site: got %v, want ErrSiteForbidden", err)
	}
	if _, err := svc.GetCookies(context.Background(), authCtx, model.GetCookiesRequest{SiteDomain: "app.example.com"}); !errors.Is(err, ErrCookiesNotFound) {
		t.Fatalf("missing snapshot on allowed subdomain: got %v, want ErrCookiesNotFound", err)
	}
	if store.lastSiteDomain != "app.example.com" || store.lastUserID != "pierre" {
		t.Fatalf("unexpected store args: user=%q site=%q", store.lastUserID, store.lastSiteDomain)
	}
}

func TestCookieReadServiceExpirationHeaderAndPartitionKey(t *testing.T) {
	fixedNow := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	futureExp := fixedNow.Add(2 * time.Hour)
	pastExp := fixedNow.Add(-1 * time.Hour)
	clientSyncedAt := fixedNow.Add(-5 * time.Minute)
	serverSyncedAt := fixedNow.Add(-4 * time.Minute)
	crossSite := false

	store := &stubCookieReadStore{
		snap: &model.StoredSiteSnapshot{
			UserID:         "pierre",
			SiteDomain:     "example.com",
			ClientID:       "550e8400-e29b-41d4-a716-446655440000",
			ClientName:     "macbook-chrome",
			CookieCount:    4,
			ClientSyncedAt: &clientSyncedAt,
			ServerSyncedAt: serverSyncedAt,
			Cookies: []model.NormalizedCookie{
				{Name: "sid", Value: "live-1", Domain: ".example.com", Path: "/", ExpiresAt: &futureExp, HTTPOnly: true, Secure: true, SameSite: "lax"},
				{Name: "api_tok", Value: "sub-path", Domain: "api.example.com", Path: "/v2", IsSession: true, Secure: true, SameSite: "strict", HostOnly: true},
				{Name: "dead", Value: "expired", Domain: ".example.com", Path: "/", ExpiresAt: &pastExp, SameSite: "lax"},
				{
					Name:         "cf_clearance",
					Value:        "chips-1",
					Domain:       ".example.com",
					Path:         "/",
					IsSession:    true,
					Secure:       true,
					SameSite:     "no_restriction",
					PartitionKey: &model.CookiePartitionKey{TopLevelSite: "https://example.com", HasCrossSiteAncestor: &crossSite},
				},
			},
		},
	}

	svc := NewCookieReadService(store)
	svc.now = func() time.Time { return fixedNow }

	authCtx := &model.AuthContext{
		UserID: "pierre",
		Scopes: []string{model.ScopeCookiesRead},
	}

	// Default: exclude expired cookies
	resp, err := svc.GetCookies(context.Background(), authCtx, model.GetCookiesRequest{
		SiteDomain: " .Example.COM. ",
		ClientID:   "550E8400-E29B-41D4-A716-446655440000",
	})
	if err != nil {
		t.Fatalf("GetCookies: %v", err)
	}
	if store.lastClientID != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("canonical client_id = %q", store.lastClientID)
	}
	if resp.CookieCount != 3 || len(resp.Cookies) != 3 {
		t.Fatalf("CookieCount = %d, len=%d, want 3", resp.CookieCount, len(resp.Cookies))
	}
	// /v2 comes first (longest path), then "/" sorted by name: cf_clearance, sid
	wantHeader := "api_tok=sub-path; cf_clearance=chips-1; sid=live-1"
	if resp.CookieHeader != wantHeader {
		t.Fatalf("CookieHeader = %q, want %q", resp.CookieHeader, wantHeader)
	}
	if resp.Cookies[2].PartitionKey == nil || resp.Cookies[2].PartitionKey.TopLevelSite != "https://example.com" {
		t.Fatalf("expected partition_key preserved, got %+v", resp.Cookies[2])
	}

	// include_expired = true returns all 4
	respAll, err := svc.GetCookies(context.Background(), authCtx, model.GetCookiesRequest{
		SiteDomain:     "example.com",
		IncludeExpired: true,
	})
	if err != nil {
		t.Fatalf("GetCookies include_expired: %v", err)
	}
	if respAll.CookieCount != 4 || respAll.CookieHeader != "api_tok=sub-path; cf_clearance=chips-1; dead=expired; sid=live-1" {
		t.Fatalf("unexpected include_expired response: %+v", respAll)
	}
}

func TestCookieReadServiceAllExpiredReturnsNonNilEmptySlice(t *testing.T) {
	fixedNow := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	pastExp := fixedNow.Add(-10 * time.Minute)
	store := &stubCookieReadStore{
		snap: &model.StoredSiteSnapshot{
			UserID:      "pierre",
			SiteDomain:  "example.com",
			ClientID:    "550e8400-e29b-41d4-a716-446655440000",
			ClientName:  "chrome",
			CookieCount: 1,
			Cookies: []model.NormalizedCookie{
				{Name: "old", Value: "v", Domain: ".example.com", Path: "/", ExpiresAt: &pastExp, SameSite: "lax"},
			},
		},
	}
	svc := NewCookieReadService(store)
	svc.now = func() time.Time { return fixedNow }

	resp, err := svc.GetCookies(context.Background(), &model.AuthContext{UserID: "pierre"}, model.GetCookiesRequest{SiteDomain: "example.com"})
	if err != nil {
		t.Fatalf("GetCookies: %v", err)
	}
	if resp.CookieCount != 0 || resp.CookieHeader != "" || resp.Cookies == nil || len(resp.Cookies) != 0 {
		t.Fatalf("unexpected all-expired response: %+v", resp)
	}
}

func TestCookieReadServiceListSitesFiltersAllowedSites(t *testing.T) {
	now := time.Now().UTC()
	store := &stubCookieReadStore{
		sites: []model.SyncedSiteSummary{
			{SiteDomain: "alpha.com", ClientID: "c1", ClientName: "Chrome", CookieCount: 2, ServerSyncedAt: now},
			{SiteDomain: "sub.alpha.com", ClientID: "c1", ClientName: "Chrome", CookieCount: 1, ServerSyncedAt: now},
			{SiteDomain: "secret.org", ClientID: "c1", ClientName: "Chrome", CookieCount: 5, ServerSyncedAt: now},
		},
	}
	svc := NewCookieReadService(store)

	if _, err := svc.ListSites(context.Background(), nil); !errors.Is(err, ErrValidation) {
		t.Fatalf("nil authCtx: got %v, want ErrValidation", err)
	}

	resp, err := svc.ListSites(context.Background(), &model.AuthContext{
		UserID:       "pierre",
		AllowedSites: []string{"alpha.com"},
	})
	if err != nil {
		t.Fatalf("ListSites: %v", err)
	}
	if len(resp.Sites) != 2 || resp.Sites[0].SiteDomain != "alpha.com" || resp.Sites[1].SiteDomain != "sub.alpha.com" {
		t.Fatalf("unexpected filtered sites: %+v", resp.Sites)
	}
}
