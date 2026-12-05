# cookie-bridge

A lightweight, self-hosted bridge for securely syncing site-scoped browser cookies from Chrome (Manifest V3) to PostgreSQL via a Go sync server, built for API-based scrapers running on a VPS.

---

## Features

- **Site-Scoped Permission Model**: Chrome MV3 extension uses `optional_host_permissions` (`chrome.permissions.request`), triggering Chrome's native security confirmation dialog whenever you authorize a new domain.
- **Multi-Client Isolation & Concurrency**: Snapshots are keyed by `(user_id, client_id, site_domain)`. Multiple browsers/profiles can sync concurrently without overwriting each other, while same-client concurrent writes serialize cleanly via PostgreSQL `FOR UPDATE` row locks.
- **Single-Row JSONB Snapshots**: Each `(user_id, client_id, site_domain)` snapshot stores its full deduplicated cookie array (including CHIPS `partition_key` metadata) in `site_sync_states.cookies_json` (`JSONB`).
- **Idempotent Snapshot Sync**: Normalized SHA-256 `content_hash` comparison skips redundant database writes when cookies have not changed.
- **CLI-Managed Scoped Bearer Tokens**: Generate, list, and revoke `cb_live_...` API tokens directly via the server CLI (`cookies:write` for extensions, `cookies:read` for scrapers). Only SHA-256 digests are persisted in PostgreSQL.
- **Scraper-Ready HTTP Read API & PostgreSQL Views**: Authenticated `GET /api/v1/cookies` (and `v_latest_site_cookies` / `v_latest_site_cookie_headers` views) return unexpired cookies and ready-to-use `Cookie` headers from the most recently synced non-empty client per site.
- **Config-File Driven**: Uses a clean JSON configuration file (`config.json`) instead of scattering secrets across environment variables.

---

## Architecture

```text
+-------------------------------+          HTTPS + Bearer Token          +----------------------+
| Chrome Extension (MV3)        |  ----------------------------------->  | Reverse Proxy (TLS)  |
| - Client A (client_id: uuid1) |     POST /api/v1/sync/cookies          | Caddy / Nginx        |
| - Client B (client_id: uuid2) |                                        +----------+-----------+
+-------------------------------+                                                   |
                                                                                    v
+-------------------------------+          HTTP / SQL (Read API/Views)   +----------------------+
| Python API Scrapers (VPS)     |  <-----------------------------------  | Go Sync Server       |
| (GET /api/v1/cookies + Token) |     GET /api/v1/cookies                | (net/http + pgx/v5)  |
+-------------------------------+                                        +----------+-----------+
                                                                                    |
                                                                                    v
                                                                         +----------------------+
                                                                         | PostgreSQL 13+       |
                                                                         | (migrations/)        |
                                                                         +----------------------+
```

---

## Project Structure

```text
cookie-bridge/
├── extension/          # Chrome Manifest V3 extension
├── server/             # Go sync server + CLI token management
│   ├── cmd/server/     # Application entrypoint (`serve`, `token`)
│   ├── internal/       # Config, auth, models, repository, service, handlers
│   ├── config.example.json
│   └── Dockerfile
├── sdk-python/         # Python client SDK for VPS scrapers (planned)
├── migrations/         # PostgreSQL schema & rollback SQL scripts
│   ├── 001_init.sql
│   ├── 001_init_down.sql
│   ├── 002_jsonb_cookies.sql
│   └── 002_jsonb_cookies_down.sql
├── LICENSE
└── README.md
```

---

## Roadmap & Status

- [x] PostgreSQL schema, JSONB snapshot storage, views, and rollback scripts (`migrations/`)
- [x] Go sync server, Bearer token auth, CLI token commands, and unit/integration tests (`server/`)
- [x] Chrome Manifest V3 extension with per-site permission prompt & background sync (`extension/`)
- [x] Read API (`GET /api/v1/cookies`, `GET /api/v1/cookies/sites`) with `cookies:read` token scope & `allowed_sites` enforcement
- [ ] Python scraper SDK (`sdk-python/`)

---

## Getting Started

### Prerequisites

- **PostgreSQL 13+**
- **Go 1.22+** (or Docker for containerized builds)

### 1. Initialize PostgreSQL

Create a dedicated database role and database, then apply the migrations:

```sql
CREATE ROLE cookie_bridge WITH LOGIN PASSWORD 'CHANGE_ME';
CREATE DATABASE cookie_bridge OWNER cookie_bridge ENCODING 'UTF8';
```

```bash
psql "postgres://cookie_bridge:CHANGE_ME@127.0.0.1:5432/cookie_bridge?sslmode=disable" \
  -v ON_ERROR_STOP=1 \
  -f migrations/001_init.sql \
  -f migrations/002_jsonb_cookies.sql
```

### 2. Configure the Go Server

```bash
cp server/config.example.json server/config.json
```

Edit `server/config.json` with your PostgreSQL credentials:

```json
{
  "database": {
    "host": "127.0.0.1",
    "port": 5432,
    "user": "cookie_bridge",
    "password": "CHANGE_ME",
    "dbname": "cookie_bridge",
    "sslmode": "disable"
  },
  "listen_addr": "127.0.0.1:8080",
  "max_body_bytes": 2097152,
  "cors_allowed_origins": "*",
  "read_timeout": "15s",
  "write_timeout": "15s",
  "idle_timeout": "60s",
  "shutdown_timeout": "10s",
  "log_level": "info"
}
```

### 3. Build & Run Tests

```bash
cd server
go test -v -race ./...
go build -o bin/cookie-bridge-server ./cmd/server
```

### 4. Issue API Tokens via CLI

Generate a write-scoped token for a browser client (plaintext token is displayed once):

```bash
./bin/cookie-bridge-server token create \
  --config config.json \
  --user pierre \
  --name macbook-chrome \
  --scopes cookies:write
```

Generate a read-scoped token for a Python scraper (optionally restricted to specific sites):

```bash
./bin/cookie-bridge-server token create \
  --config config.json \
  --user pierre \
  --name vps-scraper \
  --scopes cookies:read \
  --sites example.com
```

Manage existing tokens:

```bash
./bin/cookie-bridge-server token list --config config.json --user pierre
./bin/cookie-bridge-server token revoke --config config.json --id <token_uuid>
```

### 5. Start the Server

```bash
./bin/cookie-bridge-server serve --config config.json
```

Verify connectivity:

```bash
curl http://127.0.0.1:8080/healthz
curl -H "Authorization: Bearer <YOUR_TOKEN>" http://127.0.0.1:8080/api/v1/auth/verify
```

---

## HTTP API Reference

| Method & Path | Auth Scope | Description |
| :--- | :--- | :--- |
| `GET /healthz` | None | Service & PostgreSQL health check |
| `GET /api/v1/auth/verify` | Any valid token | Verify token validity and inspect scopes |
| `POST /api/v1/sync/cookies` | `cookies:write` | Atomically sync a site's cookie snapshot for a `client_id` |
| `GET /api/v1/cookies` | `cookies:read` | Fetch latest unexpired `cookie_header` and structured `cookies` array for `?site_domain=...` (`client_id`, `include_expired` optional) |
| `GET /api/v1/cookies/sites` | `cookies:read` | List synced sites visible to the token's `allowed_sites` |

---

## Reading Cookies from Python Scrapers & PostgreSQL

### Option A: Authenticated HTTP API (Recommended for Remote Scrapers)

```python
import requests

resp = requests.get(
    "http://127.0.0.1:8080/api/v1/cookies",
    params={"site_domain": "example.com"},
    headers={"Authorization": "Bearer <READ_TOKEN>"},
    timeout=10,
)
resp.raise_for_status()
data = resp.json()

# 1. Direct Cookie header
r1 = requests.get("https://example.com/api/me", headers={"Cookie": data["cookie_header"]})

# 2. Or load structured attributes into requests.Session
session = requests.Session()
for c in data["cookies"]:
    session.cookies.set(c["name"], c["value"], domain=c["domain"], path=c["path"])
```

### Option B: Direct PostgreSQL Views

Python scrapers with direct DB access can also query the built-in read views directly:

```sql
-- Ready-to-use HTTP Cookie header string from the latest active client:
SELECT cookie_header, server_synced_at
FROM v_latest_site_cookie_headers
WHERE user_id = 'pierre' AND site_domain = 'example.com';

-- Or structured cookie attributes for RequestsCookieJar / httpx.Cookies:
SELECT name, value, domain, path, expires_at, http_only, secure, same_site
FROM v_latest_site_cookies
WHERE user_id = 'pierre' AND site_domain = 'example.com';
```

---

## Security Notes

- Always place the Go server behind a TLS-terminating reverse proxy (e.g., Caddy or Nginx) in production; bind `listen_addr` to `127.0.0.1:8080`.
- Keep `server/config.json` out of version control (already ignored in `.gitignore`).
- Server access logs intentionally omit `Authorization` headers, query parameters, and cookie values.

---

## License

This project is licensed under the [MIT License](LICENSE).
