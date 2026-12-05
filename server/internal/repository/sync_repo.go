package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cookie-bridge/server/internal/model"
)

// SyncRepository handles transactional multi-client cookie snapshot persistence
// and read queries over single JSONB array columns (`cookies_json`) per (user, client, site) row.
type SyncRepository struct {
	pool *pgxpool.Pool
}

// NewSyncRepository creates a SyncRepository backed by pool.
func NewSyncRepository(pool *pgxpool.Pool) *SyncRepository {
	return &SyncRepository{pool: pool}
}

// SyncSiteCookies atomically persists a site's cookie snapshot as a JSONB array
// on the (user, client, site) row in `site_sync_states`.
// Concurrent requests from different clients proceed without blocking each other;
// concurrent requests for the exact same (user, client, site) serialize via FOR UPDATE.
func (r *SyncRepository) SyncSiteCookies(ctx context.Context, snap model.SyncSnapshot) (*model.SyncCookiesResponse, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin sync tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	// 1. Register or update browser client metadata.
	const upsertClientSQL = `
		INSERT INTO clients (id, user_id, client_name, user_agent, last_seen_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (user_id, id) DO UPDATE
		SET client_name  = CASE WHEN EXCLUDED.client_name <> '' THEN EXCLUDED.client_name ELSE clients.client_name END,
		    user_agent   = CASE WHEN EXCLUDED.user_agent <> '' THEN EXCLUDED.user_agent ELSE clients.user_agent END,
		    last_seen_at = NOW()
	`
	if _, err := tx.Exec(ctx, upsertClientSQL, snap.ClientID, snap.UserID, snap.ClientName, snap.UserAgent); err != nil {
		return nil, fmt.Errorf("upsert client: %w", err)
	}

	// 2. Ensure row-lock anchor exists in site_sync_states, then lock it for this (user, client, site).
	const ensureStateSQL = `
		INSERT INTO site_sync_states (user_id, client_id, site_domain)
		VALUES ($1, $2, $3)
		ON CONFLICT (user_id, client_id, site_domain) DO NOTHING
	`
	if _, err := tx.Exec(ctx, ensureStateSQL, snap.UserID, snap.ClientID, snap.SiteDomain); err != nil {
		return nil, fmt.Errorf("ensure site sync state: %w", err)
	}

	const lockStateSQL = `
		SELECT content_hash
		FROM site_sync_states
		WHERE user_id = $1 AND client_id = $2 AND site_domain = $3
		FOR UPDATE
	`
	var existingHash string
	if err := tx.QueryRow(ctx, lockStateSQL, snap.UserID, snap.ClientID, snap.SiteDomain).Scan(&existingHash); err != nil {
		return nil, fmt.Errorf("lock site sync state: %w", err)
	}

	// 3. Idempotent fast-path: skip JSONB write when snapshot hash matches.
	if existingHash != "" && existingHash == snap.ContentHash {
		const touchStateSQL = `
			UPDATE site_sync_states
			SET client_synced_at = COALESCE($4, client_synced_at),
			    server_synced_at = NOW()
			WHERE user_id = $1 AND client_id = $2 AND site_domain = $3
			RETURNING server_synced_at
		`
		var serverSyncedAt time.Time
		if err := tx.QueryRow(ctx, touchStateSQL, snap.UserID, snap.ClientID, snap.SiteDomain, snap.ClientSyncedAt).Scan(&serverSyncedAt); err != nil {
			return nil, fmt.Errorf("update unchanged sync state: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit unchanged sync tx: %w", err)
		}
		return &model.SyncCookiesResponse{
			Status:         "unchanged",
			SiteDomain:     snap.SiteDomain,
			ClientID:       snap.ClientID,
			CookieCount:    len(snap.Cookies),
			ContentHash:    snap.ContentHash,
			ServerSyncedAt: serverSyncedAt,
		}, nil
	}

	// 4. Snapshot changed: serialize full cookie list as a JSON array and persist in one row.
	cookiesPayload := snap.Cookies
	if cookiesPayload == nil {
		cookiesPayload = []model.NormalizedCookie{}
	}
	cookiesJSON, err := json.Marshal(cookiesPayload)
	if err != nil {
		return nil, fmt.Errorf("marshal cookies json: %w", err)
	}

	const updateStateSQL = `
		UPDATE site_sync_states
		SET cookie_count     = $4,
		    content_hash     = $5,
		    cookies_json     = $6::jsonb,
		    client_synced_at = $7,
		    server_synced_at = NOW()
		WHERE user_id = $1 AND client_id = $2 AND site_domain = $3
		RETURNING server_synced_at
	`
	var serverSyncedAt time.Time
	if err := tx.QueryRow(ctx, updateStateSQL,
		snap.UserID,
		snap.ClientID,
		snap.SiteDomain,
		len(snap.Cookies),
		snap.ContentHash,
		cookiesJSON,
		snap.ClientSyncedAt,
	).Scan(&serverSyncedAt); err != nil {
		return nil, fmt.Errorf("update sync state: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit sync tx: %w", err)
	}

	return &model.SyncCookiesResponse{
		Status:         "synced",
		SiteDomain:     snap.SiteDomain,
		ClientID:       snap.ClientID,
		CookieCount:    len(snap.Cookies),
		ContentHash:    snap.ContentHash,
		ServerSyncedAt: serverSyncedAt,
	}, nil
}

// GetLatestSiteCookies retrieves a site's JSONB cookie snapshot for userID.
// When clientID is empty, it selects the most recently synced non-empty client snapshot
// (matching v_latest_site_cookies). When clientID is provided, it reads that specific client's row.
func (r *SyncRepository) GetLatestSiteCookies(ctx context.Context, userID, siteDomain, clientID string) (*model.StoredSiteSnapshot, error) {
	var (
		row        pgx.Row
		rawCookies []byte
	)

	if clientID != "" {
		const byClientSQL = `
			SELECT s.user_id, s.site_domain, s.client_id::text, cl.client_name,
			       s.cookie_count, s.cookies_json, s.client_synced_at, s.server_synced_at
			FROM site_sync_states s
			JOIN clients cl
			  ON cl.user_id = s.user_id
			 AND cl.id = s.client_id
			WHERE s.user_id = $1
			  AND s.site_domain = $2
			  AND s.client_id = $3::uuid
		`
		row = r.pool.QueryRow(ctx, byClientSQL, userID, siteDomain, clientID)
	} else {
		const latestClientSQL = `
			SELECT s.user_id, s.site_domain, s.client_id::text, cl.client_name,
			       s.cookie_count, s.cookies_json, s.client_synced_at, s.server_synced_at
			FROM site_sync_states s
			JOIN clients cl
			  ON cl.user_id = s.user_id
			 AND cl.id = s.client_id
			WHERE s.user_id = $1
			  AND s.site_domain = $2
			  AND s.cookie_count > 0
			  AND jsonb_array_length(s.cookies_json) > 0
			ORDER BY s.server_synced_at DESC
			LIMIT 1
		`
		row = r.pool.QueryRow(ctx, latestClientSQL, userID, siteDomain)
	}

	var snap model.StoredSiteSnapshot
	err := row.Scan(
		&snap.UserID,
		&snap.SiteDomain,
		&snap.ClientID,
		&snap.ClientName,
		&snap.CookieCount,
		&rawCookies,
		&snap.ClientSyncedAt,
		&snap.ServerSyncedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrSnapshotNotFound
		}
		return nil, fmt.Errorf("query site cookies: %w", err)
	}

	if len(rawCookies) > 0 {
		if err := json.Unmarshal(rawCookies, &snap.Cookies); err != nil {
			return nil, fmt.Errorf("unmarshal cookies json: %w", err)
		}
	}
	if snap.Cookies == nil {
		snap.Cookies = []model.NormalizedCookie{}
	}
	return &snap, nil
}

// ListUserSyncedSites returns metadata for the latest non-empty snapshot of each synced site for userID.
func (r *SyncRepository) ListUserSyncedSites(ctx context.Context, userID string) ([]model.SyncedSiteSummary, error) {
	const q = `
		SELECT DISTINCT ON (s.site_domain)
		       s.site_domain,
		       s.client_id::text,
		       cl.client_name,
		       s.cookie_count,
		       s.client_synced_at,
		       s.server_synced_at
		FROM site_sync_states s
		JOIN clients cl
		  ON cl.user_id = s.user_id
		 AND cl.id = s.client_id
		WHERE s.user_id = $1
		  AND s.cookie_count > 0
		  AND jsonb_array_length(s.cookies_json) > 0
		ORDER BY s.site_domain ASC, s.server_synced_at DESC
	`
	rows, err := r.pool.Query(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("list synced sites: %w", err)
	}
	defer rows.Close()

	sites := make([]model.SyncedSiteSummary, 0)
	for rows.Next() {
		var item model.SyncedSiteSummary
		if err := rows.Scan(
			&item.SiteDomain,
			&item.ClientID,
			&item.ClientName,
			&item.CookieCount,
			&item.ClientSyncedAt,
			&item.ServerSyncedAt,
		); err != nil {
			return nil, fmt.Errorf("scan synced site summary: %w", err)
		}
		sites = append(sites, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate synced sites: %w", err)
	}
	return sites, nil
}
