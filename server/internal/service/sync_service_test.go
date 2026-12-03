package service

import (
	"context"
	"errors"
	"testing"

	"github.com/cookie-bridge/server/internal/model"
)

type stubSyncStore struct {
	lastSnap model.SyncSnapshot
}

func (s *stubSyncStore) SyncSiteCookies(_ context.Context, snap model.SyncSnapshot) (*model.SyncCookiesResponse, error) {
	s.lastSnap = snap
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
	}
	inB := []model.CookieInput{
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

	if len(normA) != 2 {
		t.Fatalf("len(normA) = %d, want 2", len(normA))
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
}

func TestSyncServiceValidationAndAllowedSites(t *testing.T) {
	store := &stubSyncStore{}
	svc := NewSyncService(store)

	authCtx := &model.AuthContext{
		UserID:       "pierre",
		AllowedSites: []string{"allowed.com"},
	}

	// Forbidden site
	_, err := svc.Sync(context.Background(), authCtx, "Chrome", model.SyncCookiesRequest{
		ClientID:   "550e8400-e29b-41d4-a716-446655440000",
		SiteDomain: "other.com",
	})
	if !errors.Is(err, ErrSiteForbidden) {
		t.Fatalf("expected ErrSiteForbidden, got %v", err)
	}

	// Invalid UUID
	_, err = svc.Sync(context.Background(), authCtx, "Chrome", model.SyncCookiesRequest{
		ClientID:   "not-a-uuid",
		SiteDomain: "allowed.com",
	})
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for invalid UUID, got %v", err)
	}

	// Valid sync
	resp, err := svc.Sync(context.Background(), authCtx, "Chrome/130", model.SyncCookiesRequest{
		ClientID:   "550e8400-e29b-41d4-a716-446655440000",
		ClientName: "MacBook",
		SiteDomain: ".Allowed.COM.",
		Cookies: []model.CookieInput{
			{Name: "sid", Value: "xyz", Domain: ".allowed.com", Path: "/", SameSite: "lax"},
		},
	})
	if err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	if resp.SiteDomain != "allowed.com" || resp.CookieCount != 1 {
		t.Fatalf("unexpected response: %+v", resp)
	}
}
