-- 001_init.sql
-- Cookie Bridge initial PostgreSQL schema (PostgreSQL 13+)

BEGIN;

-- 1. API Tokens for authentication & scoped authorization (write for extension, read for future scraper API)
CREATE TABLE IF NOT EXISTS api_tokens (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id       TEXT NOT NULL,
    name          TEXT NOT NULL,
    token_prefix  TEXT NOT NULL,
    token_hash    TEXT NOT NULL UNIQUE,
    scopes        TEXT[] NOT NULL DEFAULT ARRAY['cookies:write']::TEXT[],
    allowed_sites TEXT[],
    expires_at    TIMESTAMPTZ,
    revoked_at    TIMESTAMPTZ,
    last_used_at  TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_api_tokens_user_id
    ON api_tokens (user_id);

-- 2. Browser client registry (isolates multiple Chrome instances / profiles per user)
CREATE TABLE IF NOT EXISTS clients (
    id           UUID NOT NULL,
    user_id      TEXT NOT NULL,
    client_name  TEXT NOT NULL DEFAULT '',
    user_agent   TEXT NOT NULL DEFAULT '',
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, id)
);

-- 3. Per-client, per-site sync metadata & row-lock anchor for atomic concurrent snapshots
CREATE TABLE IF NOT EXISTS site_sync_states (
    user_id          TEXT NOT NULL,
    client_id        UUID NOT NULL,
    site_domain      TEXT NOT NULL,
    cookie_count     INTEGER NOT NULL DEFAULT 0,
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

CREATE INDEX IF NOT EXISTS idx_site_sync_states_latest
    ON site_sync_states (user_id, site_domain, server_synced_at DESC);

-- 4. Structured cookies synced from browser clients
CREATE TABLE IF NOT EXISTS cookies (
    id          BIGSERIAL PRIMARY KEY,
    user_id     TEXT NOT NULL,
    client_id   UUID NOT NULL,
    site_domain TEXT NOT NULL,
    name        TEXT NOT NULL,
    value       TEXT NOT NULL,
    domain      TEXT NOT NULL,
    path        TEXT NOT NULL DEFAULT '/',
    expires_at  TIMESTAMPTZ,
    http_only   BOOLEAN NOT NULL DEFAULT FALSE,
    secure      BOOLEAN NOT NULL DEFAULT FALSE,
    same_site   TEXT NOT NULL DEFAULT 'unspecified',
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

CREATE INDEX IF NOT EXISTS idx_cookies_lookup
    ON cookies (user_id, site_domain, client_id);

CREATE INDEX IF NOT EXISTS idx_cookies_expires_at
    ON cookies (expires_at)
    WHERE expires_at IS NOT NULL;

-- 5. Helper view for scrapers: returns unexpired cookies from the most recently synced
--    non-empty client for each (user_id, site_domain), avoiding cross-client session mixing.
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

COMMIT;
