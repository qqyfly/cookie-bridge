import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest';

import { saveSyncSettings, loadSyncSettings } from '../../src/settings/sync-settings.ts';
import { createSite } from '../../src/sites/site.ts';
import {
  loadSites,
  removeSiteAndPermission,
  saveSites,
  setSiteEnabled,
} from '../../src/sites/site-store.ts';
import { verifyConnection } from '../../src/sync/client.ts';
import {
  flushDirtySites,
  handleCookieChanged,
  syncEnabledSites,
} from '../../src/sync/scheduler.ts';

const REPO_ROOT = path.resolve(import.meta.dirname, '../../..');
const SERVER_BIN = path.join(REPO_ROOT, 'server/bin/cookie-bridge-server');
const SERVER_CONFIG = path.join(REPO_ROOT, 'server/config.json');

const hasLiveEnv = fs.existsSync(SERVER_BIN) && fs.existsSync(SERVER_CONFIG);

async function getFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      srv.close(() => resolve(addr.port));
    });
  });
}

async function waitForHealth(baseUrl, timeoutMs = 8000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`${baseUrl}/healthz`);
      if (res.ok) return;
    } catch {
      // Server still starting
    }
    await new Promise((r) => setTimeout(r, 150));
  }
  throw new Error(`Timed out waiting for ${baseUrl}/healthz`);
}

function cookieMatchesGetAll(cookie, details) {
  // Chrome omits partitioned cookies unless partitionKey is explicitly provided
  if (cookie.partitionKey && details.partitionKey === undefined) {
    return false;
  }

  const cookieHost = cookie.domain.replace(/^\.+/, '').toLowerCase();
  if (details.domain) {
    const targetDomain = details.domain.replace(/^\.+/, '').toLowerCase();
    return cookieHost === targetDomain || cookieHost.endsWith(`.${targetDomain}`);
  }
  if (details.url) {
    const u = new URL(details.url);
    const reqHost = u.hostname.toLowerCase();
    const reqPath = u.pathname || '/';
    const domainMatches = cookie.hostOnly
      ? cookieHost === reqHost
      : reqHost === cookieHost || reqHost.endsWith(`.${cookieHost}`);
    const pathMatches = reqPath.startsWith(cookie.path || '/');
    return domainMatches && pathMatches;
  }
  return false;
}

describe.skipIf(!hasLiveEnv)('Extension <-> Go Server <-> PostgreSQL E2E Integration', () => {
  let tmpDir;
  let tmpConfigPath;
  let serverUrl;
  let serverProc;
  let testUser;
  let tokenId;
  let rawToken;
  let wildcardTokenId;
  let wildcardRawToken;
  let storageData;
  let cookiesByDomain;
  let removedPermissionOrigins;

  beforeAll(async () => {
    const originalCfg = JSON.parse(fs.readFileSync(SERVER_CONFIG, 'utf8'));
    const port = await getFreePort();
    serverUrl = `http://127.0.0.1:${port}`;
    testUser = `test-ext-e2e-${crypto.randomUUID()}`;

    tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'cookie-bridge-e2e-'));
    tmpConfigPath = path.join(tmpDir, 'config.json');
    fs.writeFileSync(
      tmpConfigPath,
      JSON.stringify({
        ...originalCfg,
        listen_addr: `127.0.0.1:${port}`,
        log_level: 'error',
      }),
      { mode: 0o600 },
    );

    // 1. Issue a real Bearer token via server CLI restricted to example.com
    const cliOut = execFileSync(
      SERVER_BIN,
      [
        'token',
        'create',
        '--config',
        tmpConfigPath,
        '--user',
        testUser,
        '--name',
        'vitest-e2e-chrome',
        '--scopes',
        'cookies:write',
        '--sites',
        'example.com',
      ],
      { encoding: 'utf8' },
    );

    const idMatch = cliOut.match(/Token ID:\s+([0-9a-f-]+)/i);
    const tokenMatch = cliOut.match(/(cb_live_[A-Za-z0-9_-]+)/);
    if (!idMatch || !tokenMatch) {
      throw new Error(`Failed to parse CLI token create output:\n${cliOut}`);
    }
    tokenId = idMatch[1];
    rawToken = tokenMatch[1];

    // Also issue an unrestricted multi-domain token for the same user_id
    const wildcardOut = execFileSync(
      SERVER_BIN,
      [
        'token',
        'create',
        '--config',
        tmpConfigPath,
        '--user',
        testUser,
        '--name',
        'vitest-e2e-chrome-multi',
        '--scopes',
        'cookies:write',
      ],
      { encoding: 'utf8' },
    );
    const wIdMatch = wildcardOut.match(/Token ID:\s+([0-9a-f-]+)/i);
    const wTokenMatch = wildcardOut.match(/(cb_live_[A-Za-z0-9_-]+)/);
    if (!wIdMatch || !wTokenMatch) {
      throw new Error(`Failed to parse wildcard CLI token create output:\n${wildcardOut}`);
    }
    wildcardTokenId = wIdMatch[1];
    wildcardRawToken = wTokenMatch[1];

    // 2. Start real Go HTTP server pointing at PostgreSQL
    serverProc = spawn(SERVER_BIN, ['serve', '--config', tmpConfigPath], {
      stdio: 'ignore',
    });
    await waitForHealth(serverUrl);

    // 3. Stub only Chrome Extension APIs; keep global fetch real!
    storageData = {};
    removedPermissionOrigins = [];
    cookiesByDomain = {
      'https://example.com': [
        {
          name: 'session_id',
          value: 'e2e-session-v1',
          domain: '.example.com',
          path: '/',
          expirationDate: Math.floor(Date.now() / 1000) + 3600,
          httpOnly: true,
          secure: true,
          sameSite: 'lax',
          hostOnly: false,
          session: false,
          storeId: '0',
        },
        {
          name: 'csrf_token',
          value: 'csrf-123',
          domain: 'example.com',
          path: '/',
          httpOnly: false,
          secure: true,
          sameSite: 'strict',
          hostOnly: true,
          session: true,
          storeId: '0',
        },
      ],
      'https://blocked.example': [
        {
          name: 'b',
          value: '1',
          domain: 'blocked.example',
          path: '/',
          httpOnly: false,
          secure: true,
          sameSite: 'lax',
          hostOnly: true,
          session: true,
          storeId: '0',
        },
      ],
    };

    vi.stubGlobal('chrome', {
      alarms: {
        clear: vi.fn().mockResolvedValue(true),
        create: vi.fn(),
      },
      permissions: {
        contains: vi.fn().mockResolvedValue(true),
        remove: vi.fn().mockImplementation(({ origins }) => {
          removedPermissionOrigins.push(...origins);
          return Promise.resolve(true);
        }),
      },
      cookies: {
        getAll: vi.fn().mockImplementation((details) => {
          const allCookies = Object.values(cookiesByDomain).flat();
          return Promise.resolve(allCookies.filter((cookie) => cookieMatchesGetAll(cookie, details)));
        }),
      },
      storage: {
        local: {
          get: vi.fn().mockImplementation((keys) => {
            if (typeof keys === 'string') {
              return Promise.resolve({ [keys]: storageData[keys] });
            }
            const out = {};
            for (const key of keys) {
              out[key] = storageData[key];
            }
            return Promise.resolve(out);
          }),
          set: vi.fn().mockImplementation((items) => {
            Object.assign(storageData, items);
            return Promise.resolve();
          }),
          remove: vi.fn().mockImplementation((key) => {
            delete storageData[key];
            return Promise.resolve();
          }),
        },
      },
    });
  }, 15000);

  afterAll(async () => {
    vi.unstubAllGlobals();
    if (serverProc && !serverProc.killed) {
      serverProc.kill('SIGTERM');
      await new Promise((r) => setTimeout(r, 200));
    }
    if (tmpConfigPath && fs.existsSync(tmpConfigPath)) {
      for (const id of [tokenId, wildcardTokenId]) {
        if (!id) continue;
        try {
          execFileSync(SERVER_BIN, ['token', 'revoke', '--config', tmpConfigPath, '--id', id]);
        } catch {
          // Ignore cleanup errors
        }
      }
      // Best-effort DB cleanup of synthetic test user rows if podman postgres-svr is running
      try {
        const cfg = JSON.parse(fs.readFileSync(tmpConfigPath, 'utf8'));
        const pwd = cfg?.database?.password ?? '';
        const dbUser = cfg?.database?.user ?? 'cookie_bridge';
        const dbName = cfg?.database?.dbname ?? 'cookie_bridge';
        if (pwd) {
          execFileSync(
            'podman',
            [
              'exec',
              '-i',
              '-e',
              `PGPASSWORD=${pwd}`,
              'postgres-svr',
              'psql',
              '-h',
              '127.0.0.1',
              '-p',
              '5432',
              '-U',
              dbUser,
              '-d',
              dbName,
              '-c',
              `DELETE FROM clients WHERE user_id = '${testUser}'; DELETE FROM api_tokens WHERE user_id = '${testUser}';`,
            ],
            { stdio: 'ignore' },
          );
        }
      } catch {
        // Non-fatal if podman/psql is unavailable in CI
      }
    }
    if (tmpDir && fs.existsSync(tmpDir)) {
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  });

  it('1. verifies Bearer token against live /api/v1/auth/verify and rejects invalid token', async () => {
    await expect(verifyConnection(serverUrl, 'cb_live_invalid_token')).rejects.toThrow('HTTP 401');

    const verified = await verifyConnection(serverUrl, rawToken);
    expect(verified.authenticated).toBe(true);
    expect(verified.user_id).toBe(testUser);
    expect(verified.token_name).toBe('vitest-e2e-chrome');
    expect(verified.scopes).toEqual(['cookies:write']);
    expect(verified.allowed_sites).toEqual(['example.com']);
  });

  it('2. saves settings with auto UUID and syncs initial cookies -> synced', async () => {
    const saved = await saveSyncSettings({
      serverUrl,
      apiToken: rawToken,
      clientName: 'E2E-Browser-A',
      syncIntervalMinutes: 15,
    });
    expect(saved.clientId).toMatch(/^[0-9a-f-]{36}$/i);

    await saveSites([createSite('https://example.com', 1000)]);

    const result = await syncEnabledSites();
    expect(result.configured).toBe(true);
    expect(result.outcomes).toEqual([
      { origin: 'https://example.com', status: 'synced', cookieCount: 2 },
    ]);

    const sites = await loadSites();
    expect(sites[0].lastStatus).toBe('synced');
    expect(sites[0].lastCookieCount).toBe(2);
    expect(sites[0].lastSyncedAt).toBeGreaterThan(0);
  });

  it('3. deduplicates identical snapshot on repeat sync -> unchanged', async () => {
    const result = await syncEnabledSites({ origin: 'https://example.com' });
    expect(result.outcomes).toEqual([
      { origin: 'https://example.com', status: 'unchanged', cookieCount: 2 },
    ]);

    const sites = await loadSites();
    expect(sites[0].lastStatus).toBe('unchanged');
  });

  it('4. handles chrome.cookies.onChanged dirty queue and flushes updated snapshot', async () => {
    cookiesByDomain['https://example.com'].push({
      name: 'prefs',
      value: 'dark',
      domain: '.example.com',
      path: '/',
      httpOnly: false,
      secure: false,
      sameSite: 'lax',
      hostOnly: false,
      session: true,
      storeId: '0',
    });

    const matched = await handleCookieChanged({
      removed: false,
      cause: 'explicit',
      cookie: cookiesByDomain['https://example.com'][2],
    }, 60_000);
    expect(matched).toEqual(['https://example.com']);

    const flushed = await flushDirtySites();
    expect(flushed.outcomes).toEqual([
      { origin: 'https://example.com', status: 'synced', cookieCount: 3 },
    ]);
  });

  it('5. enforces token allowed_sites (HTTP 403) and records error on Site', async () => {
    const current = await loadSites();
    await saveSites([...current, createSite('https://blocked.example', 2000)]);

    const result = await syncEnabledSites({ origin: 'https://blocked.example' });
    expect(result.outcomes).toHaveLength(1);
    expect(result.outcomes[0].status).toBe('error');
    expect(result.outcomes[0].error).toContain('HTTP 403');

    const sites = await loadSites();
    const blocked = sites.find((s) => s.origin === 'https://blocked.example');
    expect(blocked?.lastStatus).toBe('error');
    expect(blocked?.lastError).toContain('HTTP 403');
  });

  it('6. respects pause toggle and revokes Chrome host permission on remove', async () => {
    await setSiteEnabled('https://example.com', false);
    await setSiteEnabled('https://blocked.example', false);

    const skippedRun = await syncEnabledSites();
    expect(skippedRun.outcomes).toEqual([]);

    const afterRemove = await removeSiteAndPermission('https://blocked.example');
    expect(afterRemove.map((s) => s.origin)).toEqual(['https://example.com']);
    expect(removedPermissionOrigins).toContain('*://*.blocked.example/*');
    expect(removedPermissionOrigins).toContain('https://blocked.example/*');
  });

  it('7. rejects requests immediately after CLI token revoke -> HTTP 401', async () => {
    const loadedSettings = await loadSyncSettings();
    expect(loadedSettings.apiToken).toBe(rawToken);

    execFileSync(SERVER_BIN, ['token', 'revoke', '--config', tmpConfigPath, '--id', tokenId]);

    await expect(verifyConnection(serverUrl, rawToken)).rejects.toThrow('HTTP 401');

    await setSiteEnabled('https://example.com', true);
    const syncAfterRevoke = await syncEnabledSites({ origin: 'https://example.com' });
    expect(syncAfterRevoke.outcomes[0].status).toBe('error');
    expect(syncAfterRevoke.outcomes[0].error).toContain('HTTP 401');
  });

  it('8. syncs multiple domains (including non-root path, subdomain, and partitioned cookies) under same user_id and client_name', async () => {
    await saveSyncSettings({
      serverUrl,
      apiToken: wildcardRawToken,
      clientName: 'E2E-Browser-A',
      syncIntervalMinutes: 15,
    });

    // Site A added on https://www.alpha-e2e.com -> server site_domain resolves to alpha-e2e.com,
    // and reads www/root cookies + /api path cookies + sibling subdomain (api.alpha-e2e.com) + Partitioned cookies.
    cookiesByDomain['https://www.alpha-e2e.com'] = [
      {
        name: 'cart_id',
        value: 'cart-v1',
        domain: '.alpha-e2e.com',
        path: '/',
        httpOnly: true,
        secure: true,
        sameSite: 'lax',
        hostOnly: false,
        session: true,
        storeId: '0',
      },
      {
        name: 'api_tok',
        value: 'api-path-v1',
        domain: 'api.alpha-e2e.com',
        path: '/api',
        httpOnly: true,
        secure: true,
        sameSite: 'lax',
        hostOnly: true,
        session: true,
        storeId: '0',
      },
      {
        name: 'cf_clearance',
        value: 'chips-v1',
        domain: '.alpha-e2e.com',
        path: '/',
        httpOnly: true,
        secure: true,
        sameSite: 'no_restriction',
        hostOnly: false,
        session: true,
        storeId: '0',
        partitionKey: { topLevelSite: 'https://alpha-e2e.com' },
      },
    ];
    cookiesByDomain['https://api.beta-e2e.org'] = [
      {
        name: 'api_sess',
        value: 'api-v1',
        domain: 'api.beta-e2e.org',
        path: '/',
        httpOnly: true,
        secure: true,
        sameSite: 'strict',
        hostOnly: true,
        session: true,
        storeId: '0',
      },
    ];
    cookiesByDomain['https://auth.gamma-e2e.net'] = [
      {
        name: 'sso',
        value: 'sso-v1',
        domain: '.gamma-e2e.net',
        path: '/',
        httpOnly: true,
        secure: true,
        sameSite: 'lax',
        hostOnly: false,
        session: true,
        storeId: '0',
      },
    ];

    // saveSites sorts by addedAt DESC: auth (3002), api (3001), www.alpha (3000)
    await saveSites([
      createSite('https://www.alpha-e2e.com', 3000),
      createSite('https://api.beta-e2e.org', 3001),
      createSite('https://auth.gamma-e2e.net', 3002),
    ]);

    // Wave 1: initial sequential sync across 3 domains
    const wave1 = await syncEnabledSites();
    expect(wave1.outcomes).toEqual([
      { origin: 'https://auth.gamma-e2e.net', status: 'synced', cookieCount: 1 },
      { origin: 'https://api.beta-e2e.org', status: 'synced', cookieCount: 1 },
      { origin: 'https://www.alpha-e2e.com', status: 'synced', cookieCount: 3 },
    ]);

    // Wave 2: mutate cookies on alpha & gamma with different sets; leave beta unchanged
    cookiesByDomain['https://www.alpha-e2e.com'] = [
      {
        name: 'cart_id',
        value: 'cart-v2',
        domain: '.alpha-e2e.com',
        path: '/',
        httpOnly: true,
        secure: true,
        sameSite: 'lax',
        hostOnly: false,
        session: true,
        storeId: '0',
      },
      {
        name: 'api_tok',
        value: 'api-path-v2',
        domain: 'api.alpha-e2e.com',
        path: '/api',
        httpOnly: true,
        secure: true,
        sameSite: 'lax',
        hostOnly: true,
        session: true,
        storeId: '0',
      },
    ];
    cookiesByDomain['https://auth.gamma-e2e.net'] = [
      {
        name: 'sso',
        value: 'sso-v2',
        domain: '.gamma-e2e.net',
        path: '/',
        httpOnly: true,
        secure: true,
        sameSite: 'lax',
        hostOnly: false,
        session: true,
        storeId: '0',
      },
      {
        name: 'mfa_verified',
        value: 'true',
        domain: '.gamma-e2e.net',
        path: '/',
        httpOnly: true,
        secure: true,
        sameSite: 'strict',
        hostOnly: false,
        session: true,
        storeId: '0',
      },
    ];

    const wave2 = await syncEnabledSites();
    expect(wave2.outcomes).toEqual([
      { origin: 'https://auth.gamma-e2e.net', status: 'synced', cookieCount: 2 },
      { origin: 'https://api.beta-e2e.org', status: 'unchanged', cookieCount: 1 },
      { origin: 'https://www.alpha-e2e.com', status: 'synced', cookieCount: 2 },
    ]);

    // Wave 3: trigger debounced onChanged for sibling subdomain cookie api.alpha-e2e.com
    const changedCookie = {
      name: 'promo',
      value: 'SAVE20',
      domain: 'api.alpha-e2e.com',
      path: '/v2',
      httpOnly: false,
      secure: true,
      sameSite: 'lax',
      hostOnly: true,
      session: true,
      storeId: '0',
    };
    cookiesByDomain['https://www.alpha-e2e.com'].push(changedCookie);
    const matched = await handleCookieChanged({
      removed: false,
      cause: 'explicit',
      cookie: changedCookie,
    }, 60_000);
    expect(matched).toEqual(['https://www.alpha-e2e.com']);

    const flushed = await flushDirtySites();
    expect(flushed.outcomes).toEqual([
      { origin: 'https://www.alpha-e2e.com', status: 'synced', cookieCount: 3 },
    ]);

    // Verify PostgreSQL single-row JSONB snapshots and read views directly via psql in podman when available
    const cfg = JSON.parse(fs.readFileSync(tmpConfigPath, 'utf8'));
    const pwd = cfg?.database?.password ?? '';
    const dbUser = cfg?.database?.user ?? 'cookie_bridge';
    const dbName = cfg?.database?.dbname ?? 'cookie_bridge';
    if (pwd) {
      const stateRows = execFileSync(
        'podman',
        [
          'exec',
          '-i',
          '-e',
          `PGPASSWORD=${pwd}`,
          'postgres-svr',
          'psql',
          '-h',
          '127.0.0.1',
          '-p',
          '5432',
          '-U',
          dbUser,
          '-d',
          dbName,
          '-At',
          '-F',
          '|',
          '-c',
          `SELECT site_domain, cookie_count, jsonb_array_length(cookies_json) FROM site_sync_states WHERE user_id = '${testUser}' AND site_domain IN ('alpha-e2e.com', 'beta-e2e.org', 'gamma-e2e.net') ORDER BY site_domain ASC;`,
        ],
        { encoding: 'utf8' },
      )
        .trim()
        .split('\n')
        .filter(Boolean);

      expect(stateRows).toEqual([
        'alpha-e2e.com|3|3',
        'beta-e2e.org|1|1',
        'gamma-e2e.net|2|2',
      ]);

      const dbRows = execFileSync(
        'podman',
        [
          'exec',
          '-i',
          '-e',
          `PGPASSWORD=${pwd}`,
          'postgres-svr',
          'psql',
          '-h',
          '127.0.0.1',
          '-p',
          '5432',
          '-U',
          dbUser,
          '-d',
          dbName,
          '-At',
          '-F',
          '|',
          '-c',
          `SELECT site_domain, client_name, cookie_count, cookie_header FROM v_latest_site_cookie_headers WHERE user_id = '${testUser}' AND site_domain IN ('alpha-e2e.com', 'beta-e2e.org', 'gamma-e2e.net') ORDER BY site_domain ASC;`,
        ],
        { encoding: 'utf8' },
      )
        .trim()
        .split('\n')
        .filter(Boolean);

      expect(dbRows).toEqual([
        'alpha-e2e.com|E2E-Browser-A|3|api_tok=api-path-v2; promo=SAVE20; cart_id=cart-v2',
        'beta-e2e.org|E2E-Browser-A|1|api_sess=api-v1',
        'gamma-e2e.net|E2E-Browser-A|2|mfa_verified=true; sso=sso-v2',
      ]);
    }
  });
});
