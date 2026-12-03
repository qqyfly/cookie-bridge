package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cookie-bridge/server/internal/auth"
	"github.com/cookie-bridge/server/internal/model"
)

// TokenRepository manages api_tokens persistence in PostgreSQL.
type TokenRepository struct {
	pool *pgxpool.Pool
}

// NewTokenRepository creates a TokenRepository backed by pool.
func NewTokenRepository(pool *pgxpool.Pool) *TokenRepository {
	return &TokenRepository{pool: pool}
}

// CreateTokenParams holds inputs for inserting a new API token hash.
type CreateTokenParams struct {
	UserID       string
	Name         string
	TokenPrefix  string
	TokenHash    string
	Scopes       []string
	AllowedSites []string
	ExpiresAt    *time.Time
}

// CreateToken inserts a new token record and returns the stored row.
func (r *TokenRepository) CreateToken(ctx context.Context, p CreateTokenParams) (*model.TokenRecord, error) {
	var allowedSites []string
	if len(p.AllowedSites) > 0 {
		allowedSites = p.AllowedSites
	}

	const q = `
		INSERT INTO api_tokens (user_id, name, token_prefix, token_hash, scopes, allowed_sites, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, user_id, name, token_prefix, token_hash, scopes, allowed_sites, expires_at, revoked_at, last_used_at, created_at
	`
	var rec model.TokenRecord
	err := r.pool.QueryRow(ctx, q,
		p.UserID,
		p.Name,
		p.TokenPrefix,
		p.TokenHash,
		p.Scopes,
		allowedSites,
		p.ExpiresAt,
	).Scan(
		&rec.ID,
		&rec.UserID,
		&rec.Name,
		&rec.TokenPrefix,
		&rec.TokenHash,
		&rec.Scopes,
		&rec.AllowedSites,
		&rec.ExpiresAt,
		&rec.RevokedAt,
		&rec.LastUsedAt,
		&rec.CreatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("insert api token: %w", err)
	}
	return &rec, nil
}

// FindByHash retrieves an api_tokens row by its SHA-256 hex digest.
func (r *TokenRepository) FindByHash(ctx context.Context, tokenHash string) (*model.TokenRecord, error) {
	const q = `
		SELECT id, user_id, name, token_prefix, token_hash, scopes, allowed_sites, expires_at, revoked_at, last_used_at, created_at
		FROM api_tokens
		WHERE token_hash = $1
	`
	var rec model.TokenRecord
	err := r.pool.QueryRow(ctx, q, tokenHash).Scan(
		&rec.ID,
		&rec.UserID,
		&rec.Name,
		&rec.TokenPrefix,
		&rec.TokenHash,
		&rec.Scopes,
		&rec.AllowedSites,
		&rec.ExpiresAt,
		&rec.RevokedAt,
		&rec.LastUsedAt,
		&rec.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, auth.ErrTokenNotFound
		}
		return nil, fmt.Errorf("query api token by hash: %w", err)
	}
	return &rec, nil
}

// TouchLastUsed updates last_used_at with a 1-minute throttle to minimize write contention.
func (r *TokenRepository) TouchLastUsed(ctx context.Context, tokenID string) error {
	const q = `
		UPDATE api_tokens
		SET last_used_at = NOW()
		WHERE id = $1
		  AND (last_used_at IS NULL OR last_used_at < NOW() - INTERVAL '1 minute')
	`
	if _, err := r.pool.Exec(ctx, q, tokenID); err != nil {
		return fmt.Errorf("update token last_used_at: %w", err)
	}
	return nil
}

// ListTokens returns tokens optionally filtered by user_id and revocation state.
func (r *TokenRepository) ListTokens(ctx context.Context, userID string, includeRevoked bool) ([]model.TokenRecord, error) {
	const q = `
		SELECT id, user_id, name, token_prefix, token_hash, scopes, allowed_sites, expires_at, revoked_at, last_used_at, created_at
		FROM api_tokens
		WHERE ($1 = '' OR user_id = $1)
		  AND ($2::boolean OR revoked_at IS NULL)
		ORDER BY created_at DESC
	`
	rows, err := r.pool.Query(ctx, q, userID, includeRevoked)
	if err != nil {
		return nil, fmt.Errorf("list api tokens: %w", err)
	}
	defer rows.Close()

	var result []model.TokenRecord
	for rows.Next() {
		var rec model.TokenRecord
		if scanErr := rows.Scan(
			&rec.ID,
			&rec.UserID,
			&rec.Name,
			&rec.TokenPrefix,
			&rec.TokenHash,
			&rec.Scopes,
			&rec.AllowedSites,
			&rec.ExpiresAt,
			&rec.RevokedAt,
			&rec.LastUsedAt,
			&rec.CreatedAt,
		); scanErr != nil {
			return nil, fmt.Errorf("scan api token row: %w", scanErr)
		}
		result = append(result, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate api token rows: %w", err)
	}
	return result, nil
}

// RevokeToken marks a token as revoked. Returns true if an active token was revoked.
func (r *TokenRepository) RevokeToken(ctx context.Context, tokenID string) (bool, error) {
	const q = `
		UPDATE api_tokens
		SET revoked_at = NOW()
		WHERE id = $1
		  AND revoked_at IS NULL
	`
	tag, err := r.pool.Exec(ctx, q, tokenID)
	if err != nil {
		return false, fmt.Errorf("revoke api token: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
