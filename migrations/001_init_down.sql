-- 001_init_down.sql
-- Rollback script for 001_init.sql

BEGIN;

DROP VIEW IF EXISTS v_latest_site_cookies;
DROP TABLE IF EXISTS cookies;
DROP TABLE IF EXISTS site_sync_states;
DROP TABLE IF EXISTS clients;
DROP TABLE IF EXISTS api_tokens;

COMMIT;
