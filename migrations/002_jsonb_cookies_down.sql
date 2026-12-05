-- =============================================================================
-- 002_jsonb_cookies_down.sql
-- Rollback migration 002: restore the normalized multi-row `cookies` table
-- from `site_sync_states.cookies_json` and drop the JSONB column.
-- =============================================================================

BEGIN;

DROP VIEW IF EXISTS v_latest_site_cookie_headers;
DROP VIEW IF EXISTS v_latest_site_cookies;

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

CREATE INDEX IF NOT EXISTS idx_cookies_lookup
    ON cookies (user_id, site_domain, client_id);

CREATE INDEX IF NOT EXISTS idx_cookies_expires_at
    ON cookies (expires_at)
    WHERE expires_at IS NOT NULL;

INSERT INTO cookies (
    user_id, client_id, site_domain,
    name, value, domain, path, expires_at,
    http_only, secure, same_site, host_only, is_session, updated_at
)
SELECT
    s.user_id,
    s.client_id,
    s.site_domain,
    elem->>'name',
    COALESCE(elem->>'value', ''),
    elem->>'domain',
    COALESCE(NULLIF(elem->>'path', ''), '/'),
    CASE
        WHEN elem->>'expires_at' IS NULL OR elem->>'expires_at' = '' THEN NULL::timestamptz
        ELSE (elem->>'expires_at')::timestamptz
    END,
    COALESCE((elem->>'http_only')::boolean, FALSE),
    COALESCE((elem->>'secure')::boolean, FALSE),
    COALESCE(elem->>'same_site', 'unspecified'),
    COALESCE((elem->>'host_only')::boolean, FALSE),
    COALESCE((elem->>'is_session')::boolean, FALSE),
    s.server_synced_at
FROM site_sync_states s
CROSS JOIN LATERAL jsonb_array_elements(s.cookies_json) AS elem
WHERE jsonb_array_length(s.cookies_json) > 0
ON CONFLICT (user_id, client_id, site_domain, domain, path, name) DO UPDATE
SET value      = EXCLUDED.value,
    expires_at = EXCLUDED.expires_at,
    http_only  = EXCLUDED.http_only,
    secure     = EXCLUDED.secure,
    same_site  = EXCLUDED.same_site,
    host_only  = EXCLUDED.host_only,
    is_session = EXCLUDED.is_session,
    updated_at = EXCLUDED.updated_at;

CREATE VIEW v_latest_site_cookies AS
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

CREATE VIEW v_latest_site_cookie_headers AS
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

ALTER TABLE site_sync_states
    DROP CONSTRAINT IF EXISTS chk_site_sync_states_cookies_json_array;

ALTER TABLE site_sync_states
    DROP COLUMN IF EXISTS cookies_json;

COMMIT;
