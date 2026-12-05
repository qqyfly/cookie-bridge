package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cookie-bridge/server/internal/auth"
	"github.com/cookie-bridge/server/internal/config"
	"github.com/cookie-bridge/server/internal/model"
	"github.com/cookie-bridge/server/internal/service"
)

func openTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	var dbURL string
	if envURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL")); envURL != "" {
		dbURL = envURL
	} else {
		candidates := []string{
			"../../config.json",
			"config.json",
		}
		for _, p := range candidates {
			if _, err := os.Stat(p); err == nil {
				cfg, err := config.Load(p)
				if err == nil {
					dbURL = cfg.DatabaseURL
					break
				}
			}
		}
	}

	if dbURL == "" {
		t.Skip("skipping PostgreSQL integration test: neither TEST_DATABASE_URL nor server/config.json is present")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Skipf("skipping PostgreSQL integration test: connect failed: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Skipf("skipping PostgreSQL integration test: ping failed: %v", err)
	}

	// Ensure schema with JSONB migration exists before running tests.
	var hasJSONB bool
	if err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'public'
			  AND table_name = 'site_sync_states'
			  AND column_name = 'cookies_json'
		)
	`).Scan(&hasJSONB); err != nil || !hasJSONB {
		pool.Close()
		t.Skip("skipping PostgreSQL integration test: site_sync_states.cookies_json column not initialized (apply migrations/002_jsonb_cookies.sql)")
	}

	t.Cleanup(func() {
		pool.Close()
	})
	return pool
}

func cleanupTestUser(t *testing.T, pool *pgxpool.Pool, userID string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = pool.Exec(ctx, `DELETE FROM clients WHERE user_id = $1`, userID)
		_, _ = pool.Exec(ctx, `DELETE FROM api_tokens WHERE user_id = $1`, userID)
	})
}

func TestTokenRepositoryIntegration(t *testing.T) {
	pool := openTestPool(t)
	repo := NewTokenRepository(pool)
	ctx := context.Background()

	testUser := "test-user-" + uuid.NewString()
	cleanupTestUser(t, pool, testUser)

	rawToken, prefix, hash, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}

	created, err := repo.CreateToken(ctx, CreateTokenParams{
		UserID:       testUser,
		Name:         "integration-chrome",
		TokenPrefix:  prefix,
		TokenHash:    hash,
		Scopes:       []string{model.ScopeCookiesWrite},
		AllowedSites: []string{"example.com"},
	})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if created.ID == "" || created.UserID != testUser || created.TokenHash != auth.HashToken(rawToken) {
		t.Fatalf("unexpected created token: %+v", created)
	}

	found, err := repo.FindByHash(ctx, hash)
	if err != nil {
		t.Fatalf("FindByHash: %v", err)
	}
	if found.ID != created.ID || len(found.AllowedSites) != 1 || found.AllowedSites[0] != "example.com" {
		t.Fatalf("unexpected FindByHash result: %+v", found)
	}

	if err := repo.TouchLastUsed(ctx, created.ID); err != nil {
		t.Fatalf("TouchLastUsed: %v", err)
	}
	afterTouch, err := repo.FindByHash(ctx, hash)
	if err != nil {
		t.Fatalf("FindByHash after touch: %v", err)
	}
	if afterTouch.LastUsedAt == nil {
		t.Fatal("expected LastUsedAt to be populated")
	}

	activeList, err := repo.ListTokens(ctx, testUser, false)
	if err != nil || len(activeList) != 1 {
		t.Fatalf("ListTokens active = %d, err=%v", len(activeList), err)
	}

	revoked, err := repo.RevokeToken(ctx, created.ID)
	if err != nil || !revoked {
		t.Fatalf("RevokeToken = (%v, %v), want (true, nil)", revoked, err)
	}

	// Second revoke should be a no-op
	revokedAgain, err := repo.RevokeToken(ctx, created.ID)
	if err != nil || revokedAgain {
		t.Fatalf("second RevokeToken = (%v, %v), want (false, nil)", revokedAgain, err)
	}

	activeAfterRevoke, err := repo.ListTokens(ctx, testUser, false)
	if err != nil || len(activeAfterRevoke) != 0 {
		t.Fatalf("expected 0 active tokens after revoke, got %d, err=%v", len(activeAfterRevoke), err)
	}
	allWithRevoked, err := repo.ListTokens(ctx, testUser, true)
	if err != nil || len(allWithRevoked) != 1 || allWithRevoked[0].RevokedAt == nil {
		t.Fatalf("expected 1 revoked token with includeRevoked=true, got %+v, err=%v", allWithRevoked, err)
	}
}

func TestSyncRepositoryLifecycleAndViewsIntegration(t *testing.T) {
	pool := openTestPool(t)
	syncRepo := NewSyncRepository(pool)
	syncSvc := service.NewSyncService(syncRepo)
	ctx := context.Background()

	testUser := "test-user-" + uuid.NewString()
	cleanupTestUser(t, pool, testUser)

	clientA := uuid.NewString()
	clientB := uuid.NewString()
	authCtx := &model.AuthContext{
		UserID: testUser,
		Scopes: []string{model.ScopeCookiesWrite},
	}

	futureExp := float64(time.Now().Add(24 * time.Hour).Unix())
	pastExp := float64(time.Now().Add(-1 * time.Hour).Unix())

	// 1. Client A first sync -> "synced"
	resp1, err := syncSvc.Sync(ctx, authCtx, "Chrome/131", model.SyncCookiesRequest{
		ClientID:   clientA,
		ClientName: "Machine-A",
		SiteDomain: "example.com",
		Cookies: []model.CookieInput{
			{Name: "sid", Value: "aaa-1", Domain: ".example.com", Path: "/", ExpirationDate: &futureExp, HTTPOnly: true, Secure: true, SameSite: "lax"},
			{Name: "stale", Value: "old", Domain: ".example.com", Path: "/", SameSite: "lax", Session: true},
			{Name: "expired_cookie", Value: "dead", Domain: ".example.com", Path: "/", ExpirationDate: &pastExp, SameSite: "lax"},
		},
	})
	if err != nil {
		t.Fatalf("client A initial sync: %v", err)
	}
	if resp1.Status != "synced" || resp1.CookieCount != 3 {
		t.Fatalf("unexpected initial sync response: %+v", resp1)
	}

	// 2. Identical snapshot -> "unchanged"
	resp2, err := syncSvc.Sync(ctx, authCtx, "Chrome/131", model.SyncCookiesRequest{
		ClientID:   clientA,
		ClientName: "Machine-A",
		SiteDomain: "example.com",
		Cookies: []model.CookieInput{
			{Name: "expired_cookie", Value: "dead", Domain: ".example.com", Path: "/", ExpirationDate: &pastExp, SameSite: "lax"},
			{Name: "stale", Value: "old", Domain: ".example.com", Path: "/", SameSite: "lax", Session: true},
			{Name: "sid", Value: "aaa-1", Domain: ".example.com", Path: "/", ExpirationDate: &futureExp, HTTPOnly: true, Secure: true, SameSite: "lax"},
		},
	})
	if err != nil {
		t.Fatalf("client A unchanged sync: %v", err)
	}
	if resp2.Status != "unchanged" {
		t.Fatalf("expected status=unchanged, got %q", resp2.Status)
	}

	// 3. Updated snapshot (removes "stale", updates "sid", adds "pref" + partitioned "cf_clearance")
	resp3, err := syncSvc.Sync(ctx, authCtx, "Chrome/131", model.SyncCookiesRequest{
		ClientID:   clientA,
		ClientName: "Machine-A",
		SiteDomain: "example.com",
		Cookies: []model.CookieInput{
			{Name: "sid", Value: "aaa-2", Domain: ".example.com", Path: "/", ExpirationDate: &futureExp, HTTPOnly: true, Secure: true, SameSite: "lax"},
			{Name: "pref", Value: "dark", Domain: ".example.com", Path: "/", SameSite: "lax", Session: true},
			{Name: "cf_clearance", Value: "chips-ok", Domain: ".example.com", Path: "/", SameSite: "no_restriction", Secure: true, Session: true, PartitionKey: &model.CookiePartitionKey{TopLevelSite: "https://example.com"}},
		},
	})
	if err != nil {
		t.Fatalf("client A update sync: %v", err)
	}
	if resp3.Status != "synced" || resp3.CookieCount != 3 {
		t.Fatalf("unexpected update sync response: %+v", resp3)
	}

	// Verify views for Client A (should show cf_clearance, pref & sid, no stale)
	var headerStr string
	var count int
	var activeClient string
	err = pool.QueryRow(ctx, `
		SELECT client_id::text, cookie_header, cookie_count
		FROM v_latest_site_cookie_headers
		WHERE user_id = $1 AND site_domain = 'example.com'
	`, testUser).Scan(&activeClient, &headerStr, &count)
	if err != nil {
		t.Fatalf("query v_latest_site_cookie_headers: %v", err)
	}
	if activeClient != clientA || count != 3 || !strings.Contains(headerStr, "sid=aaa-2") || !strings.Contains(headerStr, "pref=dark") || !strings.Contains(headerStr, "cf_clearance=chips-ok") {
		t.Fatalf("unexpected view result: client=%s count=%d header=%q", activeClient, count, headerStr)
	}

	// 4. Client B syncs the same site_domain -> view switches to Client B without overwriting Client A
	time.Sleep(10 * time.Millisecond)
	_, err = syncSvc.Sync(ctx, authCtx, "Chrome/131", model.SyncCookiesRequest{
		ClientID:   clientB,
		ClientName: "Machine-B",
		SiteDomain: "example.com",
		Cookies: []model.CookieInput{
			{Name: "sid", Value: "bbb-1", Domain: ".example.com", Path: "/", ExpirationDate: &futureExp, SameSite: "lax"},
		},
	})
	if err != nil {
		t.Fatalf("client B sync: %v", err)
	}

	err = pool.QueryRow(ctx, `
		SELECT client_id::text, cookie_header, cookie_count
		FROM v_latest_site_cookie_headers
		WHERE user_id = $1 AND site_domain = 'example.com'
	`, testUser).Scan(&activeClient, &headerStr, &count)
	if err != nil {
		t.Fatalf("query view after client B sync: %v", err)
	}
	if activeClient != clientB || headerStr != "sid=bbb-1" || count != 1 {
		t.Fatalf("expected Client B snapshot, got client=%s count=%d header=%q", activeClient, count, headerStr)
	}

	// Verify Client A cookies are still preserved in single JSONB row
	var clientACount int
	if err := pool.QueryRow(ctx, `
		SELECT jsonb_array_length(cookies_json)
		FROM site_sync_states
		WHERE user_id = $1 AND client_id = $2 AND site_domain = 'example.com'
	`, testUser, clientA).Scan(&clientACount); err != nil {
		t.Fatalf("count client A cookies_json: %v", err)
	}
	if clientACount != 3 {
		t.Fatalf("client A cookies_json length = %d, want 3 (must not be overwritten by client B)", clientACount)
	}

	// 5. Client B logs out (empty cookie list) -> view falls back to Client A
	_, err = syncSvc.Sync(ctx, authCtx, "Chrome/131", model.SyncCookiesRequest{
		ClientID:   clientB,
		ClientName: "Machine-B",
		SiteDomain: "example.com",
		Cookies:    []model.CookieInput{},
	})
	if err != nil {
		t.Fatalf("client B empty sync: %v", err)
	}
	err = pool.QueryRow(ctx, `
		SELECT client_id::text, cookie_count
		FROM v_latest_site_cookie_headers
		WHERE user_id = $1 AND site_domain = 'example.com'
	`, testUser).Scan(&activeClient, &count)
	if err != nil {
		t.Fatalf("query view fallback: %v", err)
	}
	if activeClient != clientA || count != 3 {
		t.Fatalf("expected fallback to Client A (count=3), got client=%s count=%d", activeClient, count)
	}
}

func TestSyncRepositoryReadCookiesIntegration(t *testing.T) {
	pool := openTestPool(t)
	syncRepo := NewSyncRepository(pool)
	syncSvc := service.NewSyncService(syncRepo)
	ctx := context.Background()

	testUser := "test-read-" + uuid.NewString()
	cleanupTestUser(t, pool, testUser)

	clientA := uuid.NewString()
	clientB := uuid.NewString()
	authCtx := &model.AuthContext{
		UserID: testUser,
		Scopes: []string{model.ScopeCookiesWrite},
	}

	futureExp := float64(time.Now().Add(24 * time.Hour).Unix())

	// Missing site -> ErrSnapshotNotFound
	if _, err := syncRepo.GetLatestSiteCookies(ctx, testUser, "missing.example.com", ""); !errors.Is(err, model.ErrSnapshotNotFound) {
		t.Fatalf("missing site: got %v, want ErrSnapshotNotFound", err)
	}

	// Client A syncs site 1 (with CHIPS partition_key) and site 2
	_, err := syncSvc.Sync(ctx, authCtx, "Chrome/131", model.SyncCookiesRequest{
		ClientID:   clientA,
		ClientName: "Desktop-A",
		SiteDomain: "shop.example.com",
		Cookies: []model.CookieInput{
			{Name: "sess", Value: "a-sess", Domain: ".shop.example.com", Path: "/", ExpirationDate: &futureExp, HTTPOnly: true, Secure: true, SameSite: "lax"},
			{Name: "cf_clearance", Value: "a-chips", Domain: ".shop.example.com", Path: "/", Secure: true, SameSite: "no_restriction", Session: true, PartitionKey: &model.CookiePartitionKey{TopLevelSite: "https://shop.example.com"}},
		},
	})
	if err != nil {
		t.Fatalf("client A sync shop: %v", err)
	}
	_, err = syncSvc.Sync(ctx, authCtx, "Chrome/131", model.SyncCookiesRequest{
		ClientID:   clientA,
		ClientName: "Desktop-A",
		SiteDomain: "blog.example.org",
		Cookies: []model.CookieInput{
			{Name: "reader", Value: "r1", Domain: "blog.example.org", Path: "/", SameSite: "lax", HostOnly: true, Session: true},
		},
	})
	if err != nil {
		t.Fatalf("client A sync blog: %v", err)
	}

	// Client B syncs shop.example.com more recently
	time.Sleep(10 * time.Millisecond)
	_, err = syncSvc.Sync(ctx, authCtx, "Chrome/131", model.SyncCookiesRequest{
		ClientID:   clientB,
		ClientName: "Laptop-B",
		SiteDomain: "shop.example.com",
		Cookies: []model.CookieInput{
			{Name: "sess", Value: "b-sess", Domain: ".shop.example.com", Path: "/", ExpirationDate: &futureExp, SameSite: "lax"},
		},
	})
	if err != nil {
		t.Fatalf("client B sync shop: %v", err)
	}

	// Empty clientID chooses latest non-empty client (Client B)
	latest, err := syncRepo.GetLatestSiteCookies(ctx, testUser, "shop.example.com", "")
	if err != nil {
		t.Fatalf("GetLatestSiteCookies default: %v", err)
	}
	if latest.ClientID != clientB || latest.ClientName != "Laptop-B" || len(latest.Cookies) != 1 || latest.Cookies[0].Value != "b-sess" {
		t.Fatalf("unexpected latest snapshot: %+v", latest)
	}

	// Explicit clientID selects Client A and preserves partition_key
	byClientA, err := syncRepo.GetLatestSiteCookies(ctx, testUser, "shop.example.com", clientA)
	if err != nil {
		t.Fatalf("GetLatestSiteCookies clientA: %v", err)
	}
	if byClientA.ClientID != clientA || len(byClientA.Cookies) != 2 || byClientA.Cookies[0].PartitionKey == nil {
		t.Fatalf("unexpected Client A snapshot: %+v", byClientA)
	}

	// ListUserSyncedSites returns both sites using latest non-empty client per site
	sites, err := syncRepo.ListUserSyncedSites(ctx, testUser)
	if err != nil {
		t.Fatalf("ListUserSyncedSites: %v", err)
	}
	if len(sites) != 2 || sites[0].SiteDomain != "blog.example.org" || sites[1].SiteDomain != "shop.example.com" || sites[1].ClientID != clientB {
		t.Fatalf("unexpected synced sites list: %+v", sites)
	}

	// Client B empties cookies -> GetLatestSiteCookies falls back to Client A
	_, err = syncSvc.Sync(ctx, authCtx, "Chrome/131", model.SyncCookiesRequest{
		ClientID:   clientB,
		ClientName: "Laptop-B",
		SiteDomain: "shop.example.com",
		Cookies:    []model.CookieInput{},
	})
	if err != nil {
		t.Fatalf("client B empty sync: %v", err)
	}
	fallback, err := syncRepo.GetLatestSiteCookies(ctx, testUser, "shop.example.com", "")
	if err != nil {
		t.Fatalf("GetLatestSiteCookies fallback: %v", err)
	}
	if fallback.ClientID != clientA || len(fallback.Cookies) != 2 {
		t.Fatalf("expected fallback to Client A, got %+v", fallback)
	}
}

func TestMultiDomainSequentialDifferentCookieBatchesIntegration(t *testing.T) {
	pool := openTestPool(t)
	syncRepo := NewSyncRepository(pool)
	syncSvc := service.NewSyncService(syncRepo)
	ctx := context.Background()

	testUser := "test-multidomain-repo-" + uuid.NewString()
	cleanupTestUser(t, pool, testUser)

	clientID := uuid.NewString()
	const clientName = "pierre-linux-chrome"
	authCtx := &model.AuthContext{
		UserID: testUser,
		Scopes: []string{model.ScopeCookiesWrite},
	}

	// Wave 1: submit 3 different domains sequentially with distinct cookies
	steps := []struct {
		domain     string
		cookies    []model.CookieInput
		wantStatus string
		wantCount  int
	}{
		{
			domain: "domain-one.example.com",
			cookies: []model.CookieInput{
				{Name: "a_sid", Value: "v1-a", Domain: ".domain-one.example.com", Path: "/", SameSite: "lax", Session: true},
				{Name: "a_theme", Value: "light", Domain: ".domain-one.example.com", Path: "/", SameSite: "lax", Session: true},
			},
			wantStatus: "synced",
			wantCount:  2,
		},
		{
			domain: "domain-two.example.org",
			cookies: []model.CookieInput{
				{Name: "b_tok", Value: "v1-b", Domain: "domain-two.example.org", Path: "/", SameSite: "strict", HostOnly: true, Session: true},
			},
			wantStatus: "synced",
			wantCount:  1,
		},
		{
			domain: "domain-three.example.net",
			cookies: []model.CookieInput{
				{Name: "c_cart", Value: "v1-c", Domain: ".domain-three.example.net", Path: "/", SameSite: "lax", Session: true},
				{Name: "c_region", Value: "us", Domain: ".domain-three.example.net", Path: "/", SameSite: "lax", Session: true},
			},
			wantStatus: "synced",
			wantCount:  2,
		},
		// Wave 2: update domain-one & domain-three with different cookies; repeat domain-two identically -> unchanged; then update domain-two
		{
			domain: "domain-one.example.com",
			cookies: []model.CookieInput{
				{Name: "a_sid", Value: "v2-a", Domain: ".domain-one.example.com", Path: "/", SameSite: "lax", Session: true},
				{Name: "a_csrf", Value: "csrf-2", Domain: ".domain-one.example.com", Path: "/", SameSite: "strict", Session: true},
			},
			wantStatus: "synced",
			wantCount:  2,
		},
		{
			domain: "domain-two.example.org",
			cookies: []model.CookieInput{
				{Name: "b_tok", Value: "v1-b", Domain: "domain-two.example.org", Path: "/", SameSite: "strict", HostOnly: true, Session: true},
			},
			wantStatus: "unchanged",
			wantCount:  1,
		},
		{
			domain: "domain-two.example.org",
			cookies: []model.CookieInput{
				{Name: "b_tok", Value: "v2-b", Domain: "domain-two.example.org", Path: "/", SameSite: "strict", HostOnly: true, Session: true},
				{Name: "b_flag", Value: "beta", Domain: "domain-two.example.org", Path: "/", SameSite: "lax", HostOnly: true, Session: true},
			},
			wantStatus: "synced",
			wantCount:  2,
		},
		{
			domain: "domain-three.example.net",
			cookies: []model.CookieInput{
				{Name: "c_cart", Value: "v2-c", Domain: ".domain-three.example.net", Path: "/", SameSite: "lax", Session: true},
			},
			wantStatus: "synced",
			wantCount:  1,
		},
	}

	for idx, st := range steps {
		resp, err := syncSvc.Sync(ctx, authCtx, "Chrome/131", model.SyncCookiesRequest{
			ClientID:   clientID,
			ClientName: clientName,
			SiteDomain: st.domain,
			Cookies:    st.cookies,
		})
		if err != nil {
			t.Fatalf("step %d (%s): %v", idx, st.domain, err)
		}
		if resp.Status != st.wantStatus || resp.CookieCount != st.wantCount {
			t.Fatalf("step %d (%s) = %+v, want status=%s count=%d", idx, st.domain, resp, st.wantStatus, st.wantCount)
		}
	}

	// Verify 1 client row, 3 site_sync_states rows (one JSONB row per domain), and exact latest cookies per domain
	var clientCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM clients WHERE user_id = $1 AND client_name = $2`, testUser, clientName).Scan(&clientCount); err != nil {
		t.Fatalf("count clients: %v", err)
	}
	if clientCount != 1 {
		t.Fatalf("clients count = %d, want 1", clientCount)
	}

	var stateRows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM site_sync_states WHERE user_id = $1 AND client_id = $2`, testUser, clientID).Scan(&stateRows); err != nil {
		t.Fatalf("count site_sync_states: %v", err)
	}
	if stateRows != 3 {
		t.Fatalf("site_sync_states row count = %d, want 3 (one per domain)", stateRows)
	}

	rows, err := pool.Query(ctx, `
		SELECT site_domain, client_name, cookie_header, cookie_count
		FROM v_latest_site_cookie_headers
		WHERE user_id = $1
		ORDER BY site_domain ASC
	`, testUser)
	if err != nil {
		t.Fatalf("query view: %v", err)
	}
	defer rows.Close()

	got := map[string]string{}
	for rows.Next() {
		var domain, cname, header string
		var cnt int
		if err := rows.Scan(&domain, &cname, &header, &cnt); err != nil {
			t.Fatalf("scan view row: %v", err)
		}
		if cname != clientName {
			t.Fatalf("client_name = %q, want %q", cname, clientName)
		}
		got[domain] = fmt.Sprintf("%d|%s", cnt, header)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate view rows: %v", err)
	}

	want := map[string]string{
		"domain-one.example.com":   "2|a_csrf=csrf-2; a_sid=v2-a",
		"domain-three.example.net": "1|c_cart=v2-c",
		"domain-two.example.org":   "2|b_flag=beta; b_tok=v2-b",
	}
	if len(got) != len(want) {
		t.Fatalf("got domains = %+v, want %+v", got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Fatalf("domain %s = %q, want %q", k, got[k], w)
		}
	}
}

func TestSyncRepositoryConcurrencyIntegration(t *testing.T) {
	pool := openTestPool(t)
	syncRepo := NewSyncRepository(pool)
	syncSvc := service.NewSyncService(syncRepo)
	ctx := context.Background()

	testUser := "test-conc-" + uuid.NewString()
	cleanupTestUser(t, pool, testUser)

	authCtx := &model.AuthContext{
		UserID: testUser,
		Scopes: []string{model.ScopeCookiesWrite},
	}

	// Part A: 5 different clients syncing the same site concurrently
	const numClients = 5
	clientIDs := make([]string, numClients)
	for i := 0; i < numClients; i++ {
		clientIDs[i] = uuid.NewString()
	}

	var wg sync.WaitGroup
	errCh := make(chan error, numClients*3)
	for i := 0; i < numClients; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := syncSvc.Sync(ctx, authCtx, "Chrome", model.SyncCookiesRequest{
				ClientID:   clientIDs[i],
				ClientName: fmt.Sprintf("Client-%d", i),
				SiteDomain: "concurrent.example.com",
				Cookies: []model.CookieInput{
					{Name: "token", Value: fmt.Sprintf("val-%d", i), Domain: ".concurrent.example.com", Path: "/", SameSite: "lax", Session: true},
					{Name: "extra", Value: "ok", Domain: ".concurrent.example.com", Path: "/", SameSite: "lax", Session: true},
				},
			})
			if err != nil {
				errCh <- fmt.Errorf("client %d sync: %w", i, err)
			}
		}()
	}

	// Part B: 6 concurrent racing syncs from the SAME client on the SAME site
	racingClient := uuid.NewString()
	for j := 0; j < 6; j++ {
		j := j
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := syncSvc.Sync(ctx, authCtx, "Chrome", model.SyncCookiesRequest{
				ClientID:   racingClient,
				ClientName: "Racing-Client",
				SiteDomain: "concurrent.example.com",
				Cookies: []model.CookieInput{
					{Name: "race_sid", Value: fmt.Sprintf("v-%d", j), Domain: ".concurrent.example.com", Path: "/", SameSite: "lax", Session: true},
				},
			})
			if err != nil {
				errCh <- fmt.Errorf("racing sync %d: %w", j, err)
			}
		}()
	}

	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatal(err)
	}

	// Verify all 6 clients (5 distinct + 1 racing) each have 1 JSONB row with exact cookie counts.
	for i, cid := range clientIDs {
		var cnt int
		if err := pool.QueryRow(ctx, `
			SELECT jsonb_array_length(cookies_json)
			FROM site_sync_states
			WHERE user_id = $1 AND client_id = $2 AND site_domain = 'concurrent.example.com'
		`, testUser, cid).Scan(&cnt); err != nil {
			t.Fatalf("count client %d cookies_json: %v", i, err)
		}
		if cnt != 2 {
			t.Fatalf("client %d cookies_json length = %d, want 2", i, cnt)
		}
	}

	var racingCnt int
	if err := pool.QueryRow(ctx, `
		SELECT jsonb_array_length(cookies_json)
		FROM site_sync_states
		WHERE user_id = $1 AND client_id = $2 AND site_domain = 'concurrent.example.com'
	`, testUser, racingClient).Scan(&racingCnt); err != nil {
		t.Fatalf("count racing client cookies_json: %v", err)
	}
	if racingCnt != 1 {
		t.Fatalf("racing client cookies_json length = %d, want 1", racingCnt)
	}
}
