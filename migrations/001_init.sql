-- =============================================================================
-- 001_init.sql
-- Cookie Bridge - Initial PostgreSQL Schema (PostgreSQL 13+)
--
-- Purpose:
--   1. Store CLI-issued Bearer API tokens (SHA-256 hashed) for extension auth.
--   2. Isolate synced cookies by (user_id, client_id, site_domain) so multiple
--      Chrome browsers/profiles can sync concurrently without overwriting each other.
--   3. Provide scraper-ready read views returning the latest unexpired snapshot.
--
-- Usage:
--   psql "$DATABASE_URL" -f migrations/001_init.sql
-- =============================================================================

BEGIN;

-- =============================================================================
-- 1. Table: api_tokens
--    Stores hashed Bearer tokens generated via the Go server CLI (`token create`).
--    Plaintext tokens are NEVER persisted in PostgreSQL.
-- =============================================================================
CREATE TABLE IF NOT EXISTS api_tokens (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id       TEXT NOT NULL CHECK (btrim(user_id) <> ''),
    name          TEXT NOT NULL CHECK (btrim(name) <> ''),
    token_prefix  TEXT NOT NULL CHECK (btrim(token_prefix) <> ''),
    token_hash    TEXT NOT NULL UNIQUE CHECK (char_length(token_hash) = 64),
    scopes        TEXT[] NOT NULL DEFAULT ARRAY['cookies:write']::TEXT[] CHECK (cardinality(scopes) > 0),
    allowed_sites TEXT[],
    expires_at    TIMESTAMPTZ,
    revoked_at    TIMESTAMPTZ,
    last_used_at  TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE api_tokens IS
    'Scoped API Bearer tokens generated via server CLI; stores SHA-256 hashes only.';
COMMENT ON COLUMN api_tokens.id IS
    'Unique token UUID identifier used for listing and revocation.';
COMMENT ON COLUMN api_tokens.user_id IS
    'Logical owner identifier (e.g., "pierre") used to isolate data across users.';
COMMENT ON COLUMN api_tokens.name IS
    'Human-readable label describing the device or client (e.g., "macbook-chrome").';
COMMENT ON COLUMN api_tokens.token_prefix IS
    'Non-secret leading characters of the token (e.g., "cb_live_9xK2") for CLI display.';
COMMENT ON COLUMN api_tokens.token_hash IS
    '64-character lowercase hex SHA-256 digest of the raw Bearer token.';
COMMENT ON COLUMN api_tokens.scopes IS
    'Granted permission scopes, e.g., {"cookies:write"} for extensions or {"cookies:read"} for scrapers.';
COMMENT ON COLUMN api_tokens.allowed_sites IS
    'Optional site_domain allowlist restricting this token; NULL permits all authorized sites.';
COMMENT ON COLUMN api_tokens.expires_at IS
    'Optional expiration timestamp; NULL means the token does not expire automatically.';
COMMENT ON COLUMN api_tokens.revoked_at IS
    'Timestamp when the token was manually revoked via CLI; NULL means active.';
COMMENT ON COLUMN api_tokens.last_used_at IS
    'Timestamp of the most recent authenticated API request using this token.';
COMMENT ON COLUMN api_tokens.created_at IS
    'Timestamp when the token record was created.';

-- Fast lookup of all tokens owned by a specific user (used by CLI `token list`)
CREATE INDEX IF NOT EXISTS idx_api_tokens_user_id
    ON api_tokens (user_id);

-- Partial index covering only unrevoked tokens for fast request authentication
CREATE INDEX IF NOT EXISTS idx_api_tokens_active
    ON api_tokens (token_hash)
    WHERE revoked_at IS NULL;

-- =============================================================================
-- 2. Table: clients
--    Registry of browser instances / Chrome profiles syncing cookies.
--    Each Chrome extension install generates a persistent client_id (UUID).
-- =============================================================================
CREATE TABLE IF NOT EXISTS clients (
    id           UUID NOT NULL,
    user_id      TEXT NOT NULL CHECK (btrim(user_id) <> ''),
    client_name  TEXT NOT NULL DEFAULT '',
    user_agent   TEXT NOT NULL DEFAULT '',
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, id)
);

COMMENT ON TABLE clients IS
    'Registered Chrome extension instances / profiles per user to prevent cross-device overwrites.';
COMMENT ON COLUMN clients.id IS
    'Client-generated UUID v4 stored in chrome.storage.local.';
COMMENT ON COLUMN clients.user_id IS
    'Owner user_id derived from the authenticated API token.';
COMMENT ON COLUMN clients.client_name IS
    'User-configured friendly device name (e.g., "MacBook-Chrome", "Office-PC").';
COMMENT ON COLUMN clients.user_agent IS
    'HTTP User-Agent string reported during the most recent sync request.';
COMMENT ON COLUMN clients.last_seen_at IS
    'Timestamp of the latest sync activity from this browser client.';
COMMENT ON COLUMN clients.created_at IS
    'Timestamp when this client first connected to the server.';

-- =============================================================================
-- 3. Table: site_sync_states
--    Tracks per-(user, client, site) snapshot metadata and acts as the
--    PostgreSQL row-lock anchor (SELECT ... FOR UPDATE) so concurrent syncs
--    from the same client serialize cleanly without mixing partial snapshots.
-- =============================================================================
CREATE TABLE IF NOT EXISTS site_sync_states (
    user_id          TEXT NOT NULL,
    client_id        UUID NOT NULL,
    site_domain      TEXT NOT NULL CHECK (btrim(site_domain) <> ''),
    cookie_count     INTEGER NOT NULL DEFAULT 0 CHECK (cookie_count >= 0),
    content_hash     TEXT NOT NULL DEFAULT '',
    client_synced_at TIMESTAMPTZ,
    server_synced_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, client_id, site_domain),
    CONSTRAINT fk_site_sync_states_client
        FOREIGN KEY (user_id, client_id)
        REFERENCES clients (user_id, id)
        ON DELETE CASCADE
);

COMMENT ON TABLE site_sync_states IS
    'Per-(user, client, site) sync metadata, idempotency hash, and transaction lock anchor.';
COMMENT ON COLUMN site_sync_states.user_id IS
    'Owner user_id referencing clients(user_id, id).';
COMMENT ON COLUMN site_sync_states.client_id IS
    'Browser client UUID referencing clients(user_id, id).';
COMMENT ON COLUMN site_sync_states.site_domain IS
    'Normalized target site domain configured in the extension allowlist (e.g., "example.com").';
COMMENT ON COLUMN site_sync_states.cookie_count IS
    'Number of cookies stored in the latest synced snapshot for this site and client.';
COMMENT ON COLUMN site_sync_states.content_hash IS
    'SHA-256 hash of the normalized cookie snapshot; skips child table writes when unchanged.';
COMMENT ON COLUMN site_sync_states.client_synced_at IS
    'Timestamp reported by the Chrome extension when the snapshot was captured.';
COMMENT ON COLUMN site_sync_states.server_synced_at IS
    'Authoritative server timestamp when the snapshot was committed to PostgreSQL.';
COMMENT ON COLUMN site_sync_states.created_at IS
    'Timestamp when this client-site sync state row was first created.';

-- Supports picking the most recently synced client for a given (user_id, site_domain)
CREATE INDEX IF NOT EXISTS idx_site_sync_states_latest
    ON site_sync_states (user_id, site_domain, server_synced_at DESC);

-- =============================================================================
-- 4. Table: cookies
--    Stores full Chrome cookie attributes per (user, client, site) snapshot.
--    Each sync atomically upserts active cookies and deletes removed/expired ones.
-- =============================================================================
CREATE TABLE IF NOT EXISTS cookies (
    id          BIGSERIAL PRIMARY KEY,
    user_id     TEXT NOT NULL,
    client_id   UUID NOT NULL,
    site_domain TEXT NOT NULL,
    name        TEXT NOT NULL CHECK (name <> ''),
    value       TEXT NOT NULL,
    domain      TEXT NOT NULL CHECK (domain <> ''),
    path        TEXT NOT NULL DEFAULT '/',
    expires_at  TIMESTAMPTZ,
    http_only   BOOLEAN NOT NULL DEFAULT FALSE,
    secure      BOOLEAN NOT NULL DEFAULT FALSE,
    same_site   TEXT NOT NULL DEFAULT 'unspecified'
                    CHECK (same_site IN ('unspecified', 'no_restriction', 'lax', 'strict')),
    host_only   BOOLEAN NOT NULL DEFAULT FALSE,
    is_session  BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_cookies_identity
        UNIQUE (user_id, client_id, site_domain, domain, path, name),
    CONSTRAINT fk_cookies_site_state
        FOREIGN KEY (user_id, client_id, site_domain)
        REFERENCES site_sync_states (user_id, client_id, site_domain)
        ON DELETE CASCADE
);

COMMENT ON TABLE cookies IS
    'Structured Chrome cookies synced per client and site; supports full jar or HTTP header export.';
COMMENT ON COLUMN cookies.id IS
    'Surrogate primary key.';
COMMENT ON COLUMN cookies.user_id IS
    'Owner user_id (part of foreign key to site_sync_states).';
COMMENT ON COLUMN cookies.client_id IS
    'Browser client UUID (part of foreign key to site_sync_states).';
COMMENT ON COLUMN cookies.site_domain IS
    'Target allowlisted site domain (part of foreign key to site_sync_states).';
COMMENT ON COLUMN cookies.name IS
    'Cookie name.';
COMMENT ON COLUMN cookies.value IS
    'Cookie value (stored as plaintext for direct scraper DB reads; encrypt if moving strictly to API).';
COMMENT ON COLUMN cookies.domain IS
    'Cookie domain attribute from Chrome (e.g., ".example.com" or "app.example.com").';
COMMENT ON COLUMN cookies.path IS
    'Cookie path attribute (defaults to "/").';
COMMENT ON COLUMN cookies.expires_at IS
    'Cookie expiration timestamp; NULL when is_session is TRUE.';
COMMENT ON COLUMN cookies.http_only IS
    'Whether the cookie is marked HttpOnly.';
COMMENT ON COLUMN cookies.secure IS
    'Whether the cookie requires HTTPS (Secure flag).';
COMMENT ON COLUMN cookies.same_site IS
    'Chrome SameSite policy: unspecified, no_restriction, lax, or strict.';
COMMENT ON COLUMN cookies.host_only IS
    'Whether the cookie only matches the exact host (TRUE) vs subdomains (FALSE).';
COMMENT ON COLUMN cookies.is_session IS
    'Whether the cookie is a browser session cookie without a persistent expiration.';
COMMENT ON COLUMN cookies.updated_at IS
    'Server timestamp when this cookie row was last inserted or updated.';

-- Lookup index for fetching all cookies belonging to a site/client
CREATE INDEX IF NOT EXISTS idx_cookies_lookup
    ON cookies (user_id, site_domain, client_id);

-- Partial index to speed up expiration filtering or periodic cleanup jobs
CREATE INDEX IF NOT EXISTS idx_cookies_expires_at
    ON cookies (expires_at)
    WHERE expires_at IS NOT NULL;

-- =============================================================================
-- 5. View: v_latest_site_cookies
--    Scraper-facing row-level view. Selects the single most recently synced
--    non-empty client per (user_id, site_domain) and excludes expired cookies,
--    guaranteeing cookies from different browser sessions are never mixed.
-- =============================================================================
CREATE OR REPLACE VIEW v_latest_site_cookies AS
WITH latest_client AS (
    SELECT DISTINCT ON (user_id, site_domain)
        user_id,
        site_domain,
        client_id,
        server_synced_at
    FROM site_sync_states
    WHERE cookie_count > 0
    ORDER BY user_id, site_domain, server_synced_at DESC
)
SELECT
    c.user_id,
    c.site_domain,
    c.client_id,
    cl.client_name,
    c.name,
    c.value,
    c.domain,
    c.path,
    c.expires_at,
    c.http_only,
    c.secure,
    c.same_site,
    c.host_only,
    c.is_session,
    c.updated_at,
    lc.server_synced_at
FROM latest_client lc
JOIN cookies c
  ON c.user_id = lc.user_id
 AND c.client_id = lc.client_id
 AND c.site_domain = lc.site_domain
JOIN clients cl
  ON cl.user_id = lc.user_id
 AND cl.id = lc.client_id
WHERE c.expires_at IS NULL OR c.expires_at > NOW();

COMMENT ON VIEW v_latest_site_cookies IS
    'Unexpired cookie rows from the latest non-empty synced client per (user_id, site_domain).';

-- =============================================================================
-- 6. View: v_latest_site_cookie_headers
--    Scraper-facing aggregated view. Builds a ready-to-use HTTP "Cookie"
--    header string ("name=value; ...") from v_latest_site_cookies.
-- =============================================================================
CREATE OR REPLACE VIEW v_latest_site_cookie_headers AS
SELECT
    user_id,
    site_domain,
    client_id,
    client_name,
    string_agg(name || '=' || value, '; ' ORDER BY char_length(path) DESC, name ASC) AS cookie_header,
    COUNT(*)::INTEGER AS cookie_count,
    MAX(server_synced_at) AS server_synced_at
FROM v_latest_site_cookies
GROUP BY user_id, site_domain, client_id, client_name;

COMMENT ON VIEW v_latest_site_cookie_headers IS
    'Aggregated HTTP Cookie header strings built from the latest non-empty client per site.';

COMMIT;
