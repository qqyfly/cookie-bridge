-- =============================================================================
-- 001_init_down.sql
-- Cookie Bridge - Rollback Script for 001_init.sql
--
-- Purpose:
--   Drops all views and tables created by 001_init.sql in reverse dependency
--   order so the schema can be cleanly torn down or re-applied.
--
-- Warning:
--   Executing this script permanently deletes all synced cookies, client
--   registrations, sync states, and API token records.
--
-- Usage:
--   psql "$DATABASE_URL" -f migrations/001_init_down.sql
-- =============================================================================

BEGIN;

-- 1. Drop scraper read views first (they depend on cookies, site_sync_states, and clients)
DROP VIEW IF EXISTS v_latest_site_cookie_headers;
DROP VIEW IF EXISTS v_latest_site_cookies;

-- 2. Drop child tables before parent tables (respecting foreign key dependencies)
DROP TABLE IF EXISTS cookies;          -- depends on site_sync_states
DROP TABLE IF EXISTS site_sync_states; -- depends on clients
DROP TABLE IF EXISTS clients;          -- root client registry table

-- 3. Drop independent authentication table
DROP TABLE IF EXISTS api_tokens;       -- CLI-issued Bearer token hashes

COMMIT;
