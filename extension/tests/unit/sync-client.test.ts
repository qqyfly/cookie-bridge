import { describe, expect, it, vi } from 'vitest';
import {
  buildSyncCookiesRequest,
  extractSiteDomain,
  mapChromeCookieToPayload,
  resolveSiteDomain,
  syncSiteCookies,
  verifyConnection,
} from '../../src/sync/client';

describe('sync client module', () => {
  const sampleCookie: chrome.cookies.Cookie = {
    name: 'sid',
    value: 'secret-val',
    domain: '.example.com',
    path: '/',
    expirationDate: 1796324400.5,
    httpOnly: true,
    secure: true,
    sameSite: 'lax',
    hostOnly: false,
    session: false,
    storeId: '0',
  };

  it('extracts normalized hostname and resolves registrable server site_domain', () => {
    expect(extractSiteDomain('https://Example.COM/')).toBe('example.com');
    expect(extractSiteDomain('http://localhost:3000')).toBe('localhost');
    expect(extractSiteDomain(' .Sub.Example.ORG. ')).toBe('sub.example.org');

    expect(resolveSiteDomain('https://www.example.com')).toBe('example.com');
    expect(resolveSiteDomain('https://api.app.example.com')).toBe('example.com');
    expect(resolveSiteDomain('https://shop.example.co.uk')).toBe('example.co.uk');
    expect(resolveSiteDomain('http://localhost:3000')).toBe('localhost');
  });

  it('maps Chrome cookie fields (including partitionKey) to Go snake_case CookieInput', () => {
    expect(mapChromeCookieToPayload(sampleCookie)).toEqual({
      name: 'sid',
      value: 'secret-val',
      domain: '.example.com',
      path: '/',
      expiration_date: 1796324400.5,
      http_only: true,
      secure: true,
      same_site: 'lax',
      host_only: false,
      session: false,
    });

    const partitionedPayload = mapChromeCookieToPayload({
      ...sampleCookie,
      partitionKey: {
        topLevelSite: 'https://example.com',
        hasCrossSiteAncestor: false,
      },
    });
    expect(partitionedPayload.partition_key).toEqual({
      top_level_site: 'https://example.com',
      has_cross_site_ancestor: false,
    });

    const req = buildSyncCookiesRequest({
      clientId: '550e8400-e29b-41d4-a716-446655440000',
      clientName: 'MacBook-Chrome',
      siteOrigin: 'https://www.example.com',
      cookies: [sampleCookie],
      syncedAt: new Date('2026-12-05T04:00:00.000Z'),
    });

    expect(req.site_domain).toBe('example.com');
    expect(req.synced_at).toBe('2026-12-05T04:00:00.000Z');
    expect(req.cookies).toHaveLength(1);
  });

  it('calls GET /api/v1/auth/verify with Bearer token', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({
        authenticated: true,
        user_id: 'pierre',
        token_id: 'tok-1',
        token_name: 'linux-chrome',
        scopes: ['cookies:write'],
      }), { status: 200 }),
    );

    const res = await verifyConnection('https://api.example.com/', 'cb_live_test', fetchMock);
    expect(res.user_id).toBe('pierre');
    expect(fetchMock).toHaveBeenCalledWith('https://api.example.com/api/v1/auth/verify', {
      method: 'GET',
      headers: { Authorization: 'Bearer cb_live_test' },
    });
  });

  it('calls POST /api/v1/sync/cookies and surfaces server errors cleanly', async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(
        new Response(JSON.stringify({
          status: 'synced',
          site_domain: 'example.com',
          client_id: '550e8400-e29b-41d4-a716-446655440000',
          cookie_count: 1,
          content_hash: 'abc123',
          server_synced_at: '2026-12-05T04:00:01Z',
        }), { status: 200 }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({
          error: 'token_revoked',
          message: 'api token has been revoked',
        }), { status: 401 }),
      );

    const ok = await syncSiteCookies({
      serverUrl: 'http://127.0.0.1:8080',
      apiToken: 'cb_live_test',
      clientId: '550e8400-e29b-41d4-a716-446655440000',
      clientName: 'Linux-Chrome',
      siteOrigin: 'https://example.com',
      cookies: [sampleCookie],
    }, fetchMock);

    expect(ok.status).toBe('synced');
    expect(ok.cookie_count).toBe(1);

    await expect(syncSiteCookies({
      serverUrl: 'http://127.0.0.1:8080',
      apiToken: 'cb_live_test',
      clientId: '550e8400-e29b-41d4-a716-446655440000',
      clientName: 'Linux-Chrome',
      siteOrigin: 'https://example.com',
      cookies: [sampleCookie],
    }, fetchMock)).rejects.toThrow('HTTP 401: api token has been revoked');
  });
});
