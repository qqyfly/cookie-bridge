package service

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/cookie-bridge/server/internal/model"
)

type stubSyncStore struct {
	lastSnap model.SyncSnapshot
	err      error
}

func (s *stubSyncStore) SyncSiteCookies(_ context.Context, snap model.SyncSnapshot) (*model.SyncCookiesResponse, error) {
	s.lastSnap = snap
	if s.err != nil {
		return nil, s.err
	}
	return &model.SyncCookiesResponse{
		Status:      "synced",
		SiteDomain:  snap.SiteDomain,
		ClientID:    snap.ClientID,
		CookieCount: len(snap.Cookies),
		ContentHash: snap.ContentHash,
	}, nil
}

func TestNormalizeCookiesAndDeterministicHash(t *testing.T) {
	exp := 1796324400.5
	inA := []model.CookieInput{
		{Name: "b", Value: "2", Domain: ".Example.COM", Path: "", SameSite: "none", ExpirationDate: &exp},
		{Name: "a", Value: "1", Domain: "example.com", Path: "/", SameSite: "lax", Session: true},
		// Duplicate identity should keep the latest entry
		{Name: "a", Value: "1-new", Domain: "example.com", Path: "/", SameSite: "lax", Session: true},
		// Partitioned cookie with same (domain, path, name) should coexist separately
		{Name: "a", Value: "1-part", Domain: "example.com", Path: "/", SameSite: "no_restriction", Secure: true, Session: true, PartitionKey: &model.CookiePartitionKey{TopLevelSite: "HTTPS://Example.COM"}},
	}
	inB := []model.CookieInput{
		{Name: "a", Value: "1-part", Domain: "example.com", Path: "/", SameSite: "no_restriction", Secure: true, Session: true, PartitionKey: &model.CookiePartitionKey{TopLevelSite: "https://example.com"}},
		{Name: "a", Value: "1-new", Domain: "example.com", Path: "/", SameSite: "lax", Session: true},
		{Name: "b", Value: "2", Domain: ".example.com", Path: "/", SameSite: "no_restriction", ExpirationDate: &exp},
	}

	normA, err := NormalizeCookies(inA)
	if err != nil {
		t.Fatalf("NormalizeCookies A: %v", err)
	}
	normB, err := NormalizeCookies(inB)
	if err != nil {
		t.Fatalf("NormalizeCookies B: %v", err)
	}

	if len(normA) != 3 {
		t.Fatalf("len(normA) = %d, want 3", len(normA))
	}
	// Sorted by (domain, path, name, partition_key): ".example.com" < "example.com"
	if normA[0].Domain != ".example.com" || normA[0].Path != "/" || normA[0].SameSite != "no_restriction" {
		t.Fatalf("unexpected normA[0]: %+v", normA[0])
	}
	if normA[1].Domain != "example.com" || normA[1].Value != "1-new" || !normA[1].IsSession {
		t.Fatalf("unexpected normA[1]: %+v", normA[1])
	}
	if normA[2].Domain != "example.com" || normA[2].Value != "1-part" || normA[2].PartitionKey == nil || normA[2].PartitionKey.TopLevelSite != "https://example.com" {
		t.Fatalf("unexpected normA[2]: %+v", normA[2])
	}

	hashA, err := ComputeSnapshotHash(normA)
	if err != nil {
		t.Fatalf("ComputeSnapshotHash A: %v", err)
	}
	hashB, err := ComputeSnapshotHash(normB)
	if err != nil {
		t.Fatalf("ComputeSnapshotHash B: %v", err)
	}
	if hashA != hashB {
		t.Fatalf("hashes differ: %s vs %s", hashA, hashB)
	}

	// Empty cookies should produce a valid non-empty deterministic hash.
	emptyNorm, err := NormalizeCookies(nil)
	if err != nil || len(emptyNorm) != 0 {
		t.Fatalf("expected empty normalized slice, got %+v, err=%v", emptyNorm, err)
	}
	emptyHash, err := ComputeSnapshotHash(emptyNorm)
	if err != nil || len(emptyHash) != 64 {
		t.Fatalf("unexpected empty hash: %q, err=%v", emptyHash, err)
	}
}

func TestNormalizeValidationErrors(t *testing.T) {
	if _, err := NormalizeSiteDomain("https://example.com"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for URL scheme, got %v", err)
	}
	if _, err := NormalizeSiteDomain("   "); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for empty site_domain, got %v", err)
	}

	badCookies := [][]model.CookieInput{
		{{Name: "", Domain: "example.com"}},
		{{Name: "a", Domain: ""}},
		{{Name: "a", Domain: "example.com", SameSite: "invalid_policy"}},
		{{Name: "a", Domain: "example.com", ExpirationDate: ptrFloat(math.NaN())}},
		{{Name: "a", Domain: "example.com", ExpirationDate: ptrFloat(math.Inf(1))}},
	}
	for i, tc := range badCookies {
		if _, err := NormalizeCookies(tc); !errors.Is(err, ErrValidation) {
			t.Errorf("case %d: expected ErrValidation, got %v", i, err)
		}
	}
}

func TestSyncServiceValidationAndAllowedSites(t *testing.T) {
	store := &stubSyncStore{}
	svc := NewSyncService(store)

	authCtx := &model.AuthContext{
		UserID:       "pierre",
		AllowedSites: []string{"allowed.com"},
	}

	// Missing authCtx
	if _, err := svc.Sync(context.Background(), nil, "Chrome", model.SyncCookiesRequest{}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for nil authCtx, got %v", err)
	}

	// Forbidden site
	if _, err := svc.Sync(context.Background(), authCtx, "Chrome", model.SyncCookiesRequest{
		ClientID:   "550e8400-e29b-41d4-a716-446655440000",
		SiteDomain: "other.com",
	}); !errors.Is(err, ErrSiteForbidden) {
		t.Fatalf("expected ErrSiteForbidden, got %v", err)
	}

	// Invalid UUID
	if _, err := svc.Sync(context.Background(), authCtx, "Chrome", model.SyncCookiesRequest{
		ClientID:   "not-a-uuid",
		SiteDomain: "allowed.com",
	}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid UUID, got %v", err)
	}

	// Valid sync + rune truncation on client_name & user_agent
	longName := strings.Repeat("猫", 200)
	longUA := strings.Repeat("a", 700)
	resp, err := svc.Sync(context.Background(), authCtx, longUA, model.SyncCookiesRequest{
		ClientID:   "550e8400-e29b-41d4-a716-446655440000",
		ClientName: longName,
		SiteDomain: ".Allowed.COM.",
		Cookies: []model.CookieInput{
			{Name: "sid", Value: "xyz", Domain: ".allowed.com", Path: "/", SameSite: "strict"},
		},
	})
	if err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	if resp.SiteDomain != "allowed.com" || resp.CookieCount != 1 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if len([]rune(store.lastSnap.ClientName)) != 128 {
		t.Fatalf("ClientName rune length = %d, want 128", len([]rune(store.lastSnap.ClientName)))
	}
	if len([]rune(store.lastSnap.UserAgent)) != 512 {
		t.Fatalf("UserAgent rune length = %d, want 512", len([]rune(store.lastSnap.UserAgent)))
	}
}

func ptrFloat(v float64) *float64 {
	return &v
}
