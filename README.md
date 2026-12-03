# cookie-bridge

A lightweight, self-hosted bridge for securely syncing site-scoped browser cookies from Chrome (Manifest V3) to PostgreSQL via a Go sync server, built for API-based scrapers running on a VPS.

---

## Features

- **Site-Scoped Permission Model**: Chrome MV3 extension uses `optional_host_permissions` (`chrome.permissions.request`), triggering Chrome's native security confirmation dialog whenever you authorize a new domain.
- **Multi-Client Isolation & Concurrency**: Snapshots are keyed by `(user_id, client_id, site_domain)`. Multiple browsers/profiles can sync concurrently without overwriting each other, while same-client concurrent writes serialize cleanly via PostgreSQL `FOR UPDATE` row locks.
- **Idempotent Snapshot Sync**: Normalized SHA-256 `content_hash` comparison skips redundant database writes when cookies have not changed.
- **CLI-Managed Scoped Bearer Tokens**: Generate, list, and revoke `cb_live_...` API tokens directly via the server CLI. Only SHA-256 digests are persisted in PostgreSQL.
- **Scraper-Ready PostgreSQL Views**: Built-in `v_latest_site_cookies` and `v_latest_site_cookie_headers` views return unexpired cookies from the most recently synced non-empty client per site, preventing cross-client session mixing.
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
+-------------------------------+          SQL (Read Views)              +----------------------+
| Python API Scrapers (VPS)     |  <-----------------------------------  | Go Sync Server       |
| (Direct DB now / API later)   |                                        | (net/http + pgx/v5)  |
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
├── extension/          # Chrome Manifest V3 extension (next step)
├── server/             # Go sync server + CLI token management
│   ├── cmd/server/     # Application entrypoint (`serve`, `token`)
│   ├── internal/       # Config, auth, models, repository, service, handlers
│   ├── config.example.json
│   └── Dockerfile
├── sdk-python/         # Python client SDK for VPS scrapers (planned)
├── migrations/         # PostgreSQL schema & rollback SQL scripts
│   ├── 001_init.sql
│   └── 001_init_down.sql
├── LICENSE
└── README.md
```

---

## Roadmap & Status

- [x] PostgreSQL schema, views, and rollback scripts (`migrations/`)
- [x] Go sync server, Bearer token auth, CLI token commands, and unit tests (`server/`)
- [ ] Chrome Manifest V3 extension with per-site permission prompt (`extension/`)
- [ ] Read API (`GET /api/v1/cookies`) & Python scraper SDK (`sdk-python/`)

---

## Getting Started

### Prerequisites

- **PostgreSQL 13+**
- **Go 1.22+** (or Docker for containerized builds)

### 1. Initialize PostgreSQL

Create a dedicated database role and database, then apply the initial migration:

```sql
CREATE ROLE cookie_bridge WITH LOGIN PASSWORD 'CHANGE_ME';
CREATE DATABASE cookie_bridge OWNER cookie_bridge ENCODING 'UTF8';
```

```bash
psql "postgres://cookie_bridge:CHANGE_ME@127.0.0.1:5432/cookie_bridge?sslmode=disable" \
  -v ON_ERROR_STOP=1 \
  -f migrations/001_init.sql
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

### 4. Issue an API Token via CLI

Generate a write-scoped token for a browser client (plaintext token is displayed once):

```bash
./bin/cookie-bridge-server token create \
  --config config.json \
  --user pierre \
  --name macbook-chrome \
  --scopes cookies:write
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

---

## Reading Cookies from PostgreSQL (Scrapers)

While the Go read endpoint is deferred to a later iteration, Python scrapers can query the built-in read views directly:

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
- Server access logs intentionally omit `Authorization` headers and cookie values.

---

## License

This project is licensed under the [MIT License](LICENSE).
