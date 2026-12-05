package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cookie-bridge/server/internal/auth"
	"github.com/cookie-bridge/server/internal/config"
	"github.com/cookie-bridge/server/internal/model"
	"github.com/cookie-bridge/server/internal/repository"
	"github.com/cookie-bridge/server/internal/service"
)

type testPinger struct{}

func (testPinger) Ping(_ context.Context) error { return nil }

type testTokenStore struct {
	tokens map[string]*model.TokenRecord
}

func (s *testTokenStore) FindByHash(_ context.Context, hash string) (*model.TokenRecord, error) {
	if rec, ok := s.tokens[hash]; ok {
		return rec, nil
	}
	return nil, auth.ErrTokenNotFound
}

func (s *testTokenStore) TouchLastUsed(_ context.Context, _ string) error { return nil }

type testSyncStore struct {
	lastSnap *model.SyncSnapshot
}

func (s *testSyncStore) SyncSiteCookies(_ context.Context, snap model.SyncSnapshot) (*model.SyncCookiesResponse, error) {
	copySnap := snap
	s.lastSnap = &copySnap
	return &model.SyncCookiesResponse{
		Status:         "synced",
		SiteDomain:     snap.SiteDomain,
		ClientID:       snap.ClientID,
		CookieCount:    len(snap.Cookies),
		ContentHash:    snap.ContentHash,
		ServerSyncedAt: time.Now().UTC(),
	}, nil
}

func (s *testSyncStore) GetLatestSiteCookies(_ context.Context, userID, siteDomain, _ string) (*model.StoredSiteSnapshot, error) {
	if s.lastSnap == nil || s.lastSnap.UserID != userID || s.lastSnap.SiteDomain != siteDomain {
		return nil, model.ErrSnapshotNotFound
	}
	return &model.StoredSiteSnapshot{
		UserID:         s.lastSnap.UserID,
		SiteDomain:     s.lastSnap.SiteDomain,
		ClientID:       s.lastSnap.ClientID,
		ClientName:     s.lastSnap.ClientName,
		CookieCount:    len(s.lastSnap.Cookies),
		Cookies:        s.lastSnap.Cookies,
		ClientSyncedAt: s.lastSnap.ClientSyncedAt,
		ServerSyncedAt: time.Now().UTC(),
	}, nil
}

func (s *testSyncStore) ListUserSyncedSites(_ context.Context, userID string) ([]model.SyncedSiteSummary, error) {
	if s.lastSnap == nil || s.lastSnap.UserID != userID {
		return []model.SyncedSiteSummary{}, nil
	}
	return []model.SyncedSiteSummary{
		{
			SiteDomain:     s.lastSnap.SiteDomain,
			ClientID:       s.lastSnap.ClientID,
			ClientName:     s.lastSnap.ClientName,
			CookieCount:    len(s.lastSnap.Cookies),
			ClientSyncedAt: s.lastSnap.ClientSyncedAt,
			ServerSyncedAt: time.Now().UTC(),
		},
	}, nil
}

func TestHTTPServerEndToEndWithStubs(t *testing.T) {
	writeRaw, _, writeHash, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	readRaw, _, readHash, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}

	tokenStore := &testTokenStore{
		tokens: map[string]*model.TokenRecord{
			writeHash: {
				ID:        "tok-write",
				UserID:    "pierre",
				Name:      "extension",
				TokenHash: writeHash,
				Scopes:    []string{model.ScopeCookiesWrite},
			},
			readHash: {
				ID:        "tok-read",
				UserID:    "pierre",
				Name:      "scraper",
				TokenHash: readHash,
				Scopes:    []string{model.ScopeCookiesRead},
			},
		},
	}

	memStore := &testSyncStore{}
	syncSvc := service.NewSyncService(memStore)
	readSvc := service.NewCookieReadService(memStore)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{
		MaxBodyBytes:       1 << 20,
		CORSAllowedOrigins: "*",
	}

	srv := httptest.NewServer(buildHTTPHandler(testPinger{}, tokenStore, syncSvc, readSvc, cfg, logger))
	defer srv.Close()

	// 1. /healthz works without auth
	res, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200", res.StatusCode)
	}

	// 2. /api/v1/auth/verify fails without token
	res, err = http.Get(srv.URL + "/api/v1/auth/verify")
	if err != nil {
		t.Fatalf("GET /verify unauth: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("/verify unauth status = %d, want 401", res.StatusCode)
	}

	// 3. /api/v1/auth/verify succeeds with valid write token
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/verify", nil)
	req.Header.Set("Authorization", "Bearer "+writeRaw)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /verify auth: %v", err)
	}
	var verifyBody model.VerifyAuthResponse
	_ = json.NewDecoder(res.Body).Decode(&verifyBody)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !verifyBody.Authenticated || verifyBody.UserID != "pierre" {
		t.Fatalf("unexpected /verify response: status=%d body=%+v", res.StatusCode, verifyBody)
	}

	// 4. Read-only token cannot POST /api/v1/sync/cookies -> 403
	payload := `{"client_id":"550e8400-e29b-41d4-a716-446655440000","client_name":"Chrome","site_domain":"example.com","cookies":[{"name":"sid","value":"v","domain":".example.com","path":"/","same_site":"lax"}]}`
	reqRead, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/sync/cookies", bytes.NewBufferString(payload))
	reqRead.Header.Set("Authorization", "Bearer "+readRaw)
	reqRead.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(reqRead)
	if err != nil {
		t.Fatalf("POST /sync read-only: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /sync read-only status = %d, want 403", res.StatusCode)
	}

	// 5. Write token succeeds -> 200
	reqWrite, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/sync/cookies", bytes.NewBufferString(payload))
	reqWrite.Header.Set("Authorization", "Bearer "+writeRaw)
	reqWrite.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(reqWrite)
	if err != nil {
		t.Fatalf("POST /sync write: %v", err)
	}
	var syncBody model.SyncCookiesResponse
	_ = json.NewDecoder(res.Body).Decode(&syncBody)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || syncBody.Status != "synced" || syncBody.CookieCount != 1 {
		t.Fatalf("unexpected /sync response: status=%d body=%+v", res.StatusCode, syncBody)
	}

	// 6. Wrong HTTP method -> 405
	res, err = http.Get(srv.URL + "/api/v1/sync/cookies")
	if err != nil {
		t.Fatalf("GET /sync: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /sync status = %d, want 405", res.StatusCode)
	}

	// 7. Unauthenticated GET /api/v1/cookies -> 401
	res, err = http.Get(srv.URL + "/api/v1/cookies?site_domain=example.com")
	if err != nil {
		t.Fatalf("GET /cookies unauth: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /cookies unauth status = %d, want 401", res.StatusCode)
	}

	// 8. Write-only token cannot GET /api/v1/cookies or /api/v1/cookies/sites -> 403
	reqWriteRead, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/cookies?site_domain=example.com", nil)
	reqWriteRead.Header.Set("Authorization", "Bearer "+writeRaw)
	res, err = http.DefaultClient.Do(reqWriteRead)
	if err != nil {
		t.Fatalf("GET /cookies write-only: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("GET /cookies write-only status = %d, want 403", res.StatusCode)
	}

	// 9. Read token succeeds on GET /api/v1/cookies and GET /api/v1/cookies/sites -> 200
	reqScraper, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/cookies?site_domain=example.com", nil)
	reqScraper.Header.Set("Authorization", "Bearer "+readRaw)
	res, err = http.DefaultClient.Do(reqScraper)
	if err != nil {
		t.Fatalf("GET /cookies read: %v", err)
	}
	var readBody model.GetCookiesResponse
	_ = json.NewDecoder(res.Body).Decode(&readBody)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || readBody.CookieCount != 1 || readBody.CookieHeader != "sid=v" {
		t.Fatalf("unexpected /cookies response: status=%d body=%+v", res.StatusCode, readBody)
	}

	reqSites, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/cookies/sites", nil)
	reqSites.Header.Set("Authorization", "Bearer "+readRaw)
	res, err = http.DefaultClient.Do(reqSites)
	if err != nil {
		t.Fatalf("GET /cookies/sites read: %v", err)
	}
	var sitesBody model.ListSyncedSitesResponse
	_ = json.NewDecoder(res.Body).Decode(&sitesBody)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || len(sitesBody.Sites) != 1 || sitesBody.Sites[0].SiteDomain != "example.com" {
		t.Fatalf("unexpected /cookies/sites response: status=%d body=%+v", res.StatusCode, sitesBody)
	}

	// 10. Wrong HTTP method on /api/v1/cookies -> 405
	res, err = http.Post(srv.URL+"/api/v1/cookies", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /cookies: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /cookies status = %d, want 405", res.StatusCode)
	}
}

func TestHTTPServerLivePostgreSQLIntegration(t *testing.T) {
	cfgPath := "../../config.json"
	if envURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL")); envURL == "" {
		if _, err := os.Stat(cfgPath); err != nil {
			t.Skip("skipping live PostgreSQL HTTP test: neither TEST_DATABASE_URL nor server/config.json is present")
		}
	}

	var cfg config.Config
	if envURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL")); envURL != "" {
		cfg = config.Config{
			DatabaseURL:        envURL,
			MaxBodyBytes:       2 << 20,
			CORSAllowedOrigins: "*",
		}
	} else {
		var err error
		cfg, err = config.Load(cfgPath)
		if err != nil {
			t.Skipf("skipping live PostgreSQL HTTP test: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		t.Skipf("skipping live PostgreSQL HTTP test: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Skipf("skipping live PostgreSQL HTTP test: ping failed: %v", err)
	}

	testUser := "test-http-" + uuid.NewString()
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		_, _ = pool.Exec(cctx, `DELETE FROM clients WHERE user_id = $1`, testUser)
		_, _ = pool.Exec(cctx, `DELETE FROM api_tokens WHERE user_id = $1`, testUser)
	})

	tokenRepo := repository.NewTokenRepository(pool)
	syncRepo := repository.NewSyncRepository(pool)
	syncSvc := service.NewSyncService(syncRepo)
	readSvc := service.NewCookieReadService(syncRepo)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	rawToken, prefix, hash, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	tokRec, err := tokenRepo.CreateToken(context.Background(), repository.CreateTokenParams{
		UserID:       testUser,
		Name:         "http-e2e",
		TokenPrefix:  prefix,
		TokenHash:    hash,
		Scopes:       []string{model.ScopeCookiesWrite},
		AllowedSites: []string{"example.com"},
	})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	srv := httptest.NewServer(buildHTTPHandler(pool, tokenRepo, syncSvc, readSvc, cfg, logger))
	defer srv.Close()

	// 1. /healthz reports DB up
	res, err := http.Get(srv.URL + "/healthz")
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz failed: status=%v err=%v", res, err)
	}
	res.Body.Close()

	// 2. Sync cookies persists to PostgreSQL & view returns Cookie header
	clientID := uuid.NewString()
	body := `{"client_id":"` + clientID + `","client_name":"Go-E2E","site_domain":"example.com","cookies":[{"name":"sid","value":"live123","domain":".example.com","path":"/","http_only":true,"secure":true,"same_site":"lax","session":true}]}`
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/sync/cookies", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+rawToken)
	req.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /sync: %v", err)
	}
	var syncResp model.SyncCookiesResponse
	_ = json.NewDecoder(res.Body).Decode(&syncResp)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || syncResp.Status != "synced" || syncResp.CookieCount != 1 {
		t.Fatalf("unexpected sync response: status=%d body=%+v", res.StatusCode, syncResp)
	}

	var headerVal string
	if err := pool.QueryRow(context.Background(),
		`SELECT cookie_header FROM v_latest_site_cookie_headers WHERE user_id = $1 AND site_domain = 'example.com'`,
		testUser,
	).Scan(&headerVal); err != nil || headerVal != "sid=live123" {
		t.Fatalf("unexpected view headerVal=%q err=%v", headerVal, err)
	}

	// 3. Revoke token -> subsequent request immediately rejected with 401
	if _, err := tokenRepo.RevokeToken(context.Background(), tokRec.ID); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	reqAfterRevoke, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/verify", nil)
	reqAfterRevoke.Header.Set("Authorization", "Bearer "+rawToken)
	res, err = http.DefaultClient.Do(reqAfterRevoke)
	if err != nil {
		t.Fatalf("GET /verify after revoke: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after token revoke, got %d", res.StatusCode)
	}
}

func TestHTTPMultiDomainSequentialCookieBatchesIntegration(t *testing.T) {
	cfgPath := "../../config.json"
	if envURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL")); envURL == "" {
		if _, err := os.Stat(cfgPath); err != nil {
			t.Skip("skipping live PostgreSQL HTTP test: neither TEST_DATABASE_URL nor server/config.json is present")
		}
	}

	var cfg config.Config
	if envURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL")); envURL != "" {
		cfg = config.Config{
			DatabaseURL:        envURL,
			MaxBodyBytes:       2 << 20,
			CORSAllowedOrigins: "*",
		}
	} else {
		var err error
		cfg, err = config.Load(cfgPath)
		if err != nil {
			t.Skipf("skipping live PostgreSQL HTTP test: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		t.Skipf("skipping live PostgreSQL HTTP test: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Skipf("skipping live PostgreSQL HTTP test: ping failed: %v", err)
	}

	testUser := "test-multidomain-" + uuid.NewString()
	clientName := "linux-chrome-same-user"
	clientID := uuid.NewString()
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		_, _ = pool.Exec(cctx, `DELETE FROM clients WHERE user_id = $1`, testUser)
		_, _ = pool.Exec(cctx, `DELETE FROM api_tokens WHERE user_id = $1`, testUser)
	})

	tokenRepo := repository.NewTokenRepository(pool)
	syncRepo := repository.NewSyncRepository(pool)
	syncSvc := service.NewSyncService(syncRepo)
	readSvc := service.NewCookieReadService(syncRepo)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	rawToken, prefix, hash, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if _, err := tokenRepo.CreateToken(context.Background(), repository.CreateTokenParams{
		UserID:      testUser,
		Name:        clientName,
		TokenPrefix: prefix,
		TokenHash:   hash,
		Scopes:      []string{model.ScopeCookiesWrite},
	}); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	srv := httptest.NewServer(buildHTTPHandler(pool, tokenRepo, syncSvc, readSvc, cfg, logger))
	defer srv.Close()

	postSync := func(siteDomain string, cookies []model.CookieInput) model.SyncCookiesResponse {
		t.Helper()
		reqBody, err := json.Marshal(model.SyncCookiesRequest{
			ClientID:   clientID,
			ClientName: clientName,
			SiteDomain: siteDomain,
			Cookies:    cookies,
		})
		if err != nil {
			t.Fatalf("marshal sync request: %v", err)
		}
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/sync/cookies", bytes.NewReader(reqBody))
		req.Header.Set("Authorization", "Bearer "+rawToken)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /sync %s: %v", siteDomain, err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("POST /sync %s status = %d, want 200", siteDomain, res.StatusCode)
		}
		var out model.SyncCookiesResponse
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("decode sync response: %v", err)
		}
		return out
	}

	// Sequential submissions across 3 domains under the SAME user_id and client_name, with different cookies.
	r1 := postSync("alpha.example.com", []model.CookieInput{
		{Name: "sid", Value: "alpha-v1", Domain: ".alpha.example.com", Path: "/", SameSite: "lax", Session: true},
		{Name: "theme", Value: "light", Domain: ".alpha.example.com", Path: "/", SameSite: "lax", Session: true},
	})
	if r1.Status != "synced" || r1.CookieCount != 2 {
		t.Fatalf("alpha round 1 = %+v", r1)
	}

	r2 := postSync("beta.example.org", []model.CookieInput{
		{Name: "token", Value: "beta-v1", Domain: "beta.example.org", Path: "/", SameSite: "strict", HostOnly: true, Session: true},
	})
	if r2.Status != "synced" || r2.CookieCount != 1 {
		t.Fatalf("beta round 1 = %+v", r2)
	}

	r3 := postSync("gamma.example.net", []model.CookieInput{
		{Name: "cart", Value: "g1", Domain: ".gamma.example.net", Path: "/", SameSite: "lax", Session: true},
		{Name: "lang", Value: "zh", Domain: ".gamma.example.net", Path: "/", SameSite: "lax", Session: true},
		{Name: "vip", Value: "1", Domain: ".gamma.example.net", Path: "/", SameSite: "lax", Session: true},
	})
	if r3.Status != "synced" || r3.CookieCount != 3 {
		t.Fatalf("gamma round 1 = %+v", r3)
	}

	// Second sequential wave with completely different cookie batches per domain.
	r4 := postSync("alpha.example.com", []model.CookieInput{
		{Name: "sid", Value: "alpha-v2", Domain: ".alpha.example.com", Path: "/", SameSite: "lax", Session: true},
		{Name: "csrf", Value: "c-999", Domain: ".alpha.example.com", Path: "/", SameSite: "strict", Session: true},
	})
	if r4.Status != "synced" || r4.CookieCount != 2 {
		t.Fatalf("alpha round 2 = %+v", r4)
	}

	// Beta sends unchanged first, then a modified batch.
	r5 := postSync("beta.example.org", []model.CookieInput{
		{Name: "token", Value: "beta-v1", Domain: "beta.example.org", Path: "/", SameSite: "strict", HostOnly: true, Session: true},
	})
	if r5.Status != "unchanged" {
		t.Fatalf("beta round 2 unchanged check = %+v", r5)
	}

	r6 := postSync("beta.example.org", []model.CookieInput{
		{Name: "token", Value: "beta-v2", Domain: "beta.example.org", Path: "/", SameSite: "strict", HostOnly: true, Session: true},
		{Name: "role", Value: "admin", Domain: "beta.example.org", Path: "/", SameSite: "lax", HostOnly: true, Session: true},
	})
	if r6.Status != "synced" || r6.CookieCount != 2 {
		t.Fatalf("beta round 3 = %+v", r6)
	}

	r7 := postSync("gamma.example.net", []model.CookieInput{
		{Name: "cart", Value: "g2", Domain: ".gamma.example.net", Path: "/", SameSite: "lax", Session: true},
	})
	if r7.Status != "synced" || r7.CookieCount != 1 {
		t.Fatalf("gamma round 2 = %+v", r7)
	}

	// Verify PostgreSQL view returns each domain's latest cookie batch independently under same user_id & client_name.
	rows, err := pool.Query(ctx, `
		SELECT site_domain, client_name, cookie_header, cookie_count
		FROM v_latest_site_cookie_headers
		WHERE user_id = $1
		ORDER BY site_domain ASC
	`, testUser)
	if err != nil {
		t.Fatalf("query v_latest_site_cookie_headers: %v", err)
	}
	defer rows.Close()

	type rowSummary struct {
		domain     string
		clientName string
		header     string
		count      int
	}
	var got []rowSummary
	for rows.Next() {
		var rs rowSummary
		if err := rows.Scan(&rs.domain, &rs.clientName, &rs.header, &rs.count); err != nil {
			t.Fatalf("scan view row: %v", err)
		}
		got = append(got, rs)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate view rows: %v", err)
	}

	want := []rowSummary{
		{domain: "alpha.example.com", clientName: clientName, header: "csrf=c-999; sid=alpha-v2", count: 2},
		{domain: "beta.example.org", clientName: clientName, header: "role=admin; token=beta-v2", count: 2},
		{domain: "gamma.example.net", clientName: clientName, header: "cart=g2", count: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("view rows = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestHTTPReadCookiesForScraperIntegration(t *testing.T) {
	cfgPath := "../../config.json"
	if envURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL")); envURL == "" {
		if _, err := os.Stat(cfgPath); err != nil {
			t.Skip("skipping live PostgreSQL HTTP read test: neither TEST_DATABASE_URL nor server/config.json is present")
		}
	}

	var cfg config.Config
	if envURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL")); envURL != "" {
		cfg = config.Config{
			DatabaseURL:        envURL,
			MaxBodyBytes:       2 << 20,
			CORSAllowedOrigins: "*",
		}
	} else {
		var err error
		cfg, err = config.Load(cfgPath)
		if err != nil {
			t.Skipf("skipping live PostgreSQL HTTP read test: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		t.Skipf("skipping live PostgreSQL HTTP read test: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Skipf("skipping live PostgreSQL HTTP read test: ping failed: %v", err)
	}

	testUser := "test-scraper-read-" + uuid.NewString()
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer ccancel()
		_, _ = pool.Exec(cctx, `DELETE FROM clients WHERE user_id = $1`, testUser)
		_, _ = pool.Exec(cctx, `DELETE FROM api_tokens WHERE user_id = $1`, testUser)
	})

	tokenRepo := repository.NewTokenRepository(pool)
	syncRepo := repository.NewSyncRepository(pool)
	syncSvc := service.NewSyncService(syncRepo)
	readSvc := service.NewCookieReadService(syncRepo)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	writeRaw, writePrefix, writeHash, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken write: %v", err)
	}
	if _, err := tokenRepo.CreateToken(ctx, repository.CreateTokenParams{
		UserID:      testUser,
		Name:        "chrome-writer",
		TokenPrefix: writePrefix,
		TokenHash:   writeHash,
		Scopes:      []string{model.ScopeCookiesWrite},
	}); err != nil {
		t.Fatalf("CreateToken write: %v", err)
	}

	readScopedRaw, readScopedPrefix, readScopedHash, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken scoped read: %v", err)
	}
	readScopedRec, err := tokenRepo.CreateToken(ctx, repository.CreateTokenParams{
		UserID:       testUser,
		Name:         "python-scraper-allowed",
		TokenPrefix:  readScopedPrefix,
		TokenHash:    readScopedHash,
		Scopes:       []string{model.ScopeCookiesRead},
		AllowedSites: []string{"allowed.example.com"},
	})
	if err != nil {
		t.Fatalf("CreateToken scoped read: %v", err)
	}

	readAllRaw, readAllPrefix, readAllHash, err := auth.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken all read: %v", err)
	}
	if _, err := tokenRepo.CreateToken(ctx, repository.CreateTokenParams{
		UserID:      testUser,
		Name:        "python-scraper-all",
		TokenPrefix: readAllPrefix,
		TokenHash:   readAllHash,
		Scopes:      []string{model.ScopeCookiesRead},
	}); err != nil {
		t.Fatalf("CreateToken all read: %v", err)
	}

	srv := httptest.NewServer(buildHTTPHandler(pool, tokenRepo, syncSvc, readSvc, cfg, logger))
	defer srv.Close()

	// Seed cookies from two clients via POST /api/v1/sync/cookies
	clientA := uuid.NewString()
	clientB := uuid.NewString()
	futureExp := float64(time.Now().Add(24 * time.Hour).Unix())
	pastExp := float64(time.Now().Add(-1 * time.Hour).Unix())

	postSync := func(cid, cname, site string, cookies []model.CookieInput) {
		t.Helper()
		b, _ := json.Marshal(model.SyncCookiesRequest{
			ClientID:   cid,
			ClientName: cname,
			SiteDomain: site,
			Cookies:    cookies,
		})
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/sync/cookies", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+writeRaw)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /sync: %v", err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("POST /sync status = %d, want 200", res.StatusCode)
		}
	}

	postSync(clientA, "Browser-A", "allowed.example.com", []model.CookieInput{
		{Name: "sid", Value: "a-live", Domain: ".allowed.example.com", Path: "/", ExpirationDate: &futureExp, HTTPOnly: true, Secure: true, SameSite: "lax"},
		{Name: "api_tok", Value: "a-sub", Domain: "api.allowed.example.com", Path: "/api", Secure: true, SameSite: "strict", HostOnly: true, Session: true},
		{Name: "expired_sid", Value: "dead", Domain: ".allowed.example.com", Path: "/", ExpirationDate: &pastExp, SameSite: "lax"},
		{Name: "cf_clearance", Value: "chips-a", Domain: ".allowed.example.com", Path: "/", Secure: true, SameSite: "no_restriction", Session: true, PartitionKey: &model.CookiePartitionKey{TopLevelSite: "https://allowed.example.com"}},
	})
	time.Sleep(10 * time.Millisecond)
	postSync(clientB, "Browser-B", "allowed.example.com", []model.CookieInput{
		{Name: "sid", Value: "b-live", Domain: ".allowed.example.com", Path: "/", ExpirationDate: &futureExp, HTTPOnly: true, Secure: true, SameSite: "lax"},
	})
	postSync(clientA, "Browser-A", "other.example.org", []model.CookieInput{
		{Name: "secret", Value: "s1", Domain: ".other.example.org", Path: "/", SameSite: "lax", Session: true},
	})

	doGet := func(path, token string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		return res
	}

	// 1. Unauthenticated request -> 401
	res := doGet("/api/v1/cookies?site_domain=allowed.example.com", "")
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", res.StatusCode)
	}

	// 2. Write-only token -> 403 insufficient_scope
	res = doGet("/api/v1/cookies?site_domain=allowed.example.com", writeRaw)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("write-only token status = %d, want 403", res.StatusCode)
	}

	// 3. Site-restricted read token querying unauthorized site -> 403 site_forbidden
	res = doGet("/api/v1/cookies?site_domain=other.example.org", readScopedRaw)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("forbidden site status = %d, want 403", res.StatusCode)
	}

	// 4. Site-restricted read token querying allowed site -> 200 latest non-empty client (Browser-B)
	res = doGet("/api/v1/cookies?site_domain=allowed.example.com", readScopedRaw)
	var latestResp model.GetCookiesResponse
	_ = json.NewDecoder(res.Body).Decode(&latestResp)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || latestResp.ClientID != clientB || latestResp.CookieCount != 1 || latestResp.CookieHeader != "sid=b-live" {
		t.Fatalf("unexpected latest /cookies response: status=%d body=%+v", res.StatusCode, latestResp)
	}

	// 5. Specifying client_id=clientA excludes expired cookie by default and preserves partition_key
	res = doGet("/api/v1/cookies?site_domain=allowed.example.com&client_id="+clientA, readScopedRaw)
	var clientAResp model.GetCookiesResponse
	_ = json.NewDecoder(res.Body).Decode(&clientAResp)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || clientAResp.ClientID != clientA || clientAResp.CookieCount != 3 {
		t.Fatalf("unexpected clientA /cookies response: status=%d body=%+v", res.StatusCode, clientAResp)
	}
	if clientAResp.CookieHeader != "api_tok=a-sub; cf_clearance=chips-a; sid=a-live" {
		t.Fatalf("unexpected clientA cookie_header = %q", clientAResp.CookieHeader)
	}

	// 6. include_expired=true returns all 4 cookies including expired_sid
	res = doGet("/api/v1/cookies?site_domain=allowed.example.com&client_id="+clientA+"&include_expired=true", readScopedRaw)
	var allExpResp model.GetCookiesResponse
	_ = json.NewDecoder(res.Body).Decode(&allExpResp)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || allExpResp.CookieCount != 4 || !strings.Contains(allExpResp.CookieHeader, "expired_sid=dead") {
		t.Fatalf("unexpected include_expired response: status=%d body=%+v", res.StatusCode, allExpResp)
	}

	// 7. GET /api/v1/cookies/sites respects token allowed_sites filter
	res = doGet("/api/v1/cookies/sites", readScopedRaw)
	var scopedSites model.ListSyncedSitesResponse
	_ = json.NewDecoder(res.Body).Decode(&scopedSites)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || len(scopedSites.Sites) != 1 || scopedSites.Sites[0].SiteDomain != "allowed.example.com" {
		t.Fatalf("unexpected scoped /cookies/sites response: status=%d body=%+v", res.StatusCode, scopedSites)
	}

	res = doGet("/api/v1/cookies/sites", readAllRaw)
	var allSites model.ListSyncedSitesResponse
	_ = json.NewDecoder(res.Body).Decode(&allSites)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || len(allSites.Sites) != 2 {
		t.Fatalf("unexpected unrestricted /cookies/sites response: status=%d body=%+v", res.StatusCode, allSites)
	}

	// 8. Missing site -> 404
	res = doGet("/api/v1/cookies?site_domain=never-synced.example.com", readAllRaw)
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown site status = %d, want 404", res.StatusCode)
	}

	// 9. Revoking read token immediately blocks subsequent scraper calls -> 401
	if _, err := tokenRepo.RevokeToken(ctx, readScopedRec.ID); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	res = doGet("/api/v1/cookies?site_domain=allowed.example.com", readScopedRaw)
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked read token status = %d, want 401", res.StatusCode)
	}
}
