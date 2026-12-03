package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cookie-bridge/server/internal/model"
)

// SyncRepository handles transactional multi-client cookie snapshot persistence.
type SyncRepository struct {
	pool *pgxpool.Pool
}

// NewSyncRepository creates a SyncRepository backed by pool.
func NewSyncRepository(pool *pgxpool.Pool) *SyncRepository {
	return &SyncRepository{pool: pool}
}

// SyncSiteCookies atomically persists a site's cookie snapshot for a specific (user, client, site).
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

	// 3. Idempotent fast-path: skip cookie table writes when snapshot hash matches.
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

	// 4. Snapshot changed: reconcile removed cookies and upsert active cookies.
	if len(snap.Cookies) == 0 {
		const clearCookiesSQL = `
			DELETE FROM cookies
			WHERE user_id = $1 AND client_id = $2 AND site_domain = $3
		`
		if _, err := tx.Exec(ctx, clearCookiesSQL, snap.UserID, snap.ClientID, snap.SiteDomain); err != nil {
			return nil, fmt.Errorf("clear site cookies: %w", err)
		}
	} else {
		if err := reconcileCookies(ctx, tx, snap); err != nil {
			return nil, err
		}
	}

	// 5. Update sync state metadata and commit.
	const updateStateSQL = `
		UPDATE site_sync_states
		SET cookie_count     = $4,
		    content_hash     = $5,
		    client_synced_at = $6,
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

func reconcileCookies(ctx context.Context, tx pgx.Tx, snap model.SyncSnapshot) error {
	incomingKeys := make(map[string]struct{}, len(snap.Cookies))
	for _, c := range snap.Cookies {
		incomingKeys[cookieIdentityKey(c.Domain, c.Path, c.Name)] = struct{}{}
	}

	// Identify cookies present in DB that were removed or expired in the browser snapshot.
	const selectExistingSQL = `
		SELECT id, domain, path, name
		FROM cookies
		WHERE user_id = $1 AND client_id = $2 AND site_domain = $3
	`
	rows, err := tx.Query(ctx, selectExistingSQL, snap.UserID, snap.ClientID, snap.SiteDomain)
	if err != nil {
		return fmt.Errorf("query existing cookies: %w", err)
	}

	var staleIDs []int64
	for rows.Next() {
		var (
			id     int64
			domain string
			path   string
			name   string
		)
		if scanErr := rows.Scan(&id, &domain, &path, &name); scanErr != nil {
			rows.Close()
			return fmt.Errorf("scan existing cookie key: %w", scanErr)
		}
		if _, keep := incomingKeys[cookieIdentityKey(domain, path, name)]; !keep {
			staleIDs = append(staleIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate existing cookies: %w", err)
	}
	rows.Close()

	if len(staleIDs) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM cookies WHERE id = ANY($1)`, staleIDs); err != nil {
			return fmt.Errorf("delete stale cookies: %w", err)
		}
	}

	// Batch upsert all incoming cookies.
	const upsertCookieSQL = `
		INSERT INTO cookies (
			user_id, client_id, site_domain,
			name, value, domain, path, expires_at,
			http_only, secure, same_site, host_only, is_session, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NOW())
		ON CONFLICT (user_id, client_id, site_domain, domain, path, name) DO UPDATE
		SET value      = EXCLUDED.value,
		    expires_at = EXCLUDED.expires_at,
		    http_only  = EXCLUDED.http_only,
		    secure     = EXCLUDED.secure,
		    same_site  = EXCLUDED.same_site,
		    host_only  = EXCLUDED.host_only,
		    is_session = EXCLUDED.is_session,
		    updated_at = NOW()
	`
	batch := &pgx.Batch{}
	for _, c := range snap.Cookies {
		batch.Queue(upsertCookieSQL,
			snap.UserID,
			snap.ClientID,
			snap.SiteDomain,
			c.Name,
			c.Value,
			c.Domain,
			c.Path,
			c.ExpiresAt,
			c.HTTPOnly,
			c.Secure,
			c.SameSite,
			c.HostOnly,
			c.IsSession,
		)
	}

	br := tx.SendBatch(ctx, batch)
	for i := 0; i < len(snap.Cookies); i++ {
		if _, execErr := br.Exec(); execErr != nil {
			_ = br.Close()
			return fmt.Errorf("batch upsert cookie[%d]: %w", i, execErr)
		}
	}
	if closeErr := br.Close(); closeErr != nil {
		return fmt.Errorf("close cookie batch: %w", closeErr)
	}

	return nil
}

func cookieIdentityKey(domain, path, name string) string {
	return domain + "\x00" + path + "\x00" + name
}
