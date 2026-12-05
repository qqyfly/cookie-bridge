-- =============================================================================
-- 002_jsonb_cookies.sql
-- Cookie Bridge - Store per-(user, client, site) cookies as a single JSONB
-- array column on site_sync_states instead of multiple rows in `cookies`.
--
-- Usage:
--   psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f migrations/002_jsonb_cookies.sql
-- =============================================================================

BEGIN;

-- 1. Add cookies_json column to site_sync_states (strictly one row per (user_id, client_id, site_domain)).
ALTER TABLE site_sync_states
    ADD COLUMN IF NOT EXISTS cookies_json JSONB NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE site_sync_states
    DROP CONSTRAINT IF EXISTS chk_site_sync_states_cookies_json_array;

ALTER TABLE site_sync_states
    ADD CONSTRAINT chk_site_sync_states_cookies_json_array
    CHECK (jsonb_typeof(cookies_json) = 'array');

COMMENT ON TABLE site_sync_states IS
    'Per-(user, client, site) sync snapshot: holds cookie array as JSONB, hash, and FOR UPDATE lock anchor.';
COMMENT ON COLUMN site_sync_states.cookies_json IS
    'Full Chrome cookie array for this (user_id, client_id, site_domain) stored as a single JSONB array.';

-- 2. Backfill any existing rows from legacy `cookies` table into `site_sync_states.cookies_json`.
DO $$
BEGIN
    IF to_regclass('public.cookies') IS NOT NULL THEN
        UPDATE site_sync_states s
        SET cookies_json = COALESCE((
            SELECT jsonb_agg(
                jsonb_build_object(
                    'name', c.name,
                    'value', c.value,
                    'domain', c.domain,
                    'path', c.path,
                    'expires_at', c.expires_at,
                    'http_only', c.http_only,
                    'secure', c.secure,
                    'same_site', c.same_site,
                    'host_only', c.host_only,
                    'is_session', c.is_session
                )
                ORDER BY c.domain ASC, c.path ASC, c.name ASC
            )
            FROM cookies c
            WHERE c.user_id = s.user_id
              AND c.client_id = s.client_id
              AND c.site_domain = s.site_domain
        ), '[]'::jsonb)
        WHERE EXISTS (
            SELECT 1
            FROM cookies c
            WHERE c.user_id = s.user_id
              AND c.client_id = s.client_id
              AND c.site_domain = s.site_domain
        );
    END IF;
END $$;

-- 3. Rebuild scraper views from site_sync_states.cookies_json before dropping `cookies`.
DROP VIEW IF EXISTS v_latest_site_cookie_headers;
DROP VIEW IF EXISTS v_latest_site_cookies;

DROP TABLE IF EXISTS cookies;

CREATE VIEW v_latest_site_cookies AS
WITH latest_client AS (
    SELECT DISTINCT ON (user_id, site_domain)
        user_id,
        site_domain,
        client_id,
        cookies_json,
        server_synced_at
    FROM site_sync_states
    WHERE cookie_count > 0
      AND jsonb_array_length(cookies_json) > 0
    ORDER BY user_id, site_domain, server_synced_at DESC
)
SELECT
    lc.user_id,
    lc.site_domain,
    lc.client_id,
    cl.client_name,
    elem->>'name' AS name,
    COALESCE(elem->>'value', '') AS value,
    elem->>'domain' AS domain,
    COALESCE(NULLIF(elem->>'path', ''), '/') AS path,
    CASE
        WHEN elem->>'expires_at' IS NULL OR elem->>'expires_at' = '' THEN NULL::timestamptz
        ELSE (elem->>'expires_at')::timestamptz
    END AS expires_at,
    COALESCE((elem->>'http_only')::boolean, FALSE) AS http_only,
    COALESCE((elem->>'secure')::boolean, FALSE) AS secure,
    COALESCE(elem->>'same_site', 'unspecified') AS same_site,
    COALESCE((elem->>'host_only')::boolean, FALSE) AS host_only,
    COALESCE((elem->>'is_session')::boolean, FALSE) AS is_session,
    lc.server_synced_at AS updated_at,
    lc.server_synced_at
FROM latest_client lc
JOIN clients cl
  ON cl.user_id = lc.user_id
 AND cl.id = lc.client_id
CROSS JOIN LATERAL jsonb_array_elements(lc.cookies_json) AS elem
WHERE (
    elem->>'expires_at' IS NULL
    OR elem->>'expires_at' = ''
    OR (elem->>'expires_at')::timestamptz > NOW()
);

COMMENT ON VIEW v_latest_site_cookies IS
    'Unexpired cookie rows expanded from the latest non-empty cookies_json snapshot per (user_id, site_domain).';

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

COMMENT ON VIEW v_latest_site_cookie_headers IS
    'Aggregated HTTP Cookie header strings built from the latest non-empty JSONB snapshot per site.';

COMMIT;
