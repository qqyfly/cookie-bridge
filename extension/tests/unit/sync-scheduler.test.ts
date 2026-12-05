import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  configurePeriodicAlarm,
  DEBOUNCE_ALARM_NAME,
  DIRTY_ORIGINS_STORAGE_KEY,
  flushDirtySites,
  handleCookieChanged,
  matchesSiteDomain,
  PERIODIC_ALARM_NAME,
  syncEnabledSites,
} from '../../src/sync/scheduler';
import { loadSites } from '../../src/sites/site-store';

describe('sync scheduler module', () => {
  let storageData: Record<string, unknown>;
  let alarmsClearMock: ReturnType<typeof vi.fn>;
  let alarmsCreateMock: ReturnType<typeof vi.fn>;
  let permissionsContainsMock: ReturnType<typeof vi.fn>;
  let cookiesGetAllMock: ReturnType<typeof vi.fn>;
  let fetchMock: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    vi.useFakeTimers();

    storageData = {
      'cookiesync.serverUrl': 'http://127.0.0.1:8080',
      'cookiesync.apiToken': 'cb_live_testtoken',
      'cookiesync.clientId': '550e8400-e29b-41d4-a716-446655440000',
      'cookiesync.clientName': 'Linux-Chrome',
      'cookiesync.syncIntervalMinutes': 15,
      'cookiesync.sites': [
        { origin: 'https://example.com', addedAt: 100, enabled: true },
        { origin: 'https://paused.example', addedAt: 200, enabled: false },
      ],
    };

    alarmsClearMock = vi.fn().mockResolvedValue(true);
    alarmsCreateMock = vi.fn();
    permissionsContainsMock = vi.fn().mockResolvedValue(true);
    cookiesGetAllMock = vi.fn().mockResolvedValue([
      {
        name: 'sid',
        value: 'v1',
        domain: '.example.com',
        path: '/',
        httpOnly: true,
        secure: true,
        sameSite: 'lax',
        hostOnly: false,
        session: true,
        storeId: '0',
      },
    ]);

    fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({
        status: 'synced',
        site_domain: 'example.com',
        client_id: '550e8400-e29b-41d4-a716-446655440000',
        cookie_count: 1,
        content_hash: 'hash123',
        server_synced_at: '2026-12-05T04:10:00Z',
      }), { status: 200 }),
    );

    vi.stubGlobal('fetch', fetchMock);
    vi.stubGlobal('chrome', {
      alarms: {
        clear: alarmsClearMock,
        create: alarmsCreateMock,
      },
      permissions: {
        contains: permissionsContainsMock,
      },
      cookies: {
        getAll: cookiesGetAllMock,
      },
      storage: {
        local: {
          get: vi.fn().mockImplementation((keys: string | string[]) => {
            if (typeof keys === 'string') {
              return Promise.resolve({ [keys]: storageData[keys] });
            }
            const out: Record<string, unknown> = {};
            for (const key of keys) {
              out[key] = storageData[key];
            }
            return Promise.resolve(out);
          }),
          set: vi.fn().mockImplementation((items: Record<string, unknown>) => {
            Object.assign(storageData, items);
            return Promise.resolve();
          }),
        },
      },
    });
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it('matches cookie domains across whole site and subdomains', () => {
    expect(matchesSiteDomain('.example.com', 'https://example.com')).toBe(true);
    expect(matchesSiteDomain('.example.com', 'https://app.example.com')).toBe(true);
    expect(matchesSiteDomain('app.example.com', 'https://example.com')).toBe(true);
    expect(matchesSiteDomain('api.example.com', 'https://www.example.com')).toBe(true);
    expect(matchesSiteDomain('shop.example.co.uk', 'https://www.example.co.uk')).toBe(true);
    expect(matchesSiteDomain('evil-example.com', 'https://www.example.com')).toBe(false);
    expect(matchesSiteDomain('.other.com', 'https://example.com')).toBe(false);
  });

  it('configures periodic chrome.alarms using configured interval', async () => {
    await configurePeriodicAlarm();
    expect(alarmsClearMock).toHaveBeenCalledWith(PERIODIC_ALARM_NAME);
    expect(alarmsCreateMock).toHaveBeenCalledWith(PERIODIC_ALARM_NAME, { periodInMinutes: 15 });
  });

  it('debounces cookie changes for enabled sites and ignores paused/unrelated sites', async () => {
    const matchedPaused = await handleCookieChanged({
      removed: false,
      cause: 'explicit',
      cookie: {
        name: 'p',
        value: '1',
        domain: '.paused.example',
        path: '/',
        httpOnly: false,
        secure: true,
        sameSite: 'lax',
        hostOnly: false,
        session: true,
        storeId: '0',
      },
    }, 3000);
    expect(matchedPaused).toEqual([]);

    const matchedEnabled = await handleCookieChanged({
      removed: false,
      cause: 'explicit',
      cookie: {
        name: 'sid',
        value: 'v1',
        domain: '.example.com',
        path: '/',
        httpOnly: true,
        secure: true,
        sameSite: 'lax',
        hostOnly: false,
        session: true,
        storeId: '0',
      },
    }, 3000);

    expect(matchedEnabled).toEqual(['https://example.com']);
    expect(storageData[DIRTY_ORIGINS_STORAGE_KEY]).toEqual(['https://example.com']);
    expect(alarmsCreateMock).toHaveBeenCalledWith(DEBOUNCE_ALARM_NAME, { delayInMinutes: 0.5 });

    // Not yet flushed before debounce timeout
    expect(fetchMock).not.toHaveBeenCalled();

    // Advance debounce timer and flush pending async tasks
    await vi.advanceTimersByTimeAsync(3000);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(storageData[DIRTY_ORIGINS_STORAGE_KEY]).toEqual([]);

    const sites = await loadSites();
    const exampleSite = sites.find((s) => s.origin === 'https://example.com');
    expect(exampleSite?.lastStatus).toBe('synced');
    expect(exampleSite?.lastCookieCount).toBe(1);
  });

  it('flushDirtySites and syncEnabledSites handle missing config and errors gracefully', async () => {
    storageData['cookiesync.apiToken'] = '';
    const unconfigured = await syncEnabledSites();
    expect(unconfigured.configured).toBe(false);

    storageData['cookiesync.apiToken'] = 'cb_live_testtoken';
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ error: 'internal_error', message: 'db down' }), { status: 500 }),
    );
    storageData[DIRTY_ORIGINS_STORAGE_KEY] = ['https://example.com'];

    const res = await flushDirtySites();
    expect(res.configured).toBe(true);
    expect(res.outcomes).toEqual([
      { origin: 'https://example.com', status: 'error', error: 'HTTP 500: db down' },
    ]);

    const sites = await loadSites();
    const exampleSite = sites.find((s) => s.origin === 'https://example.com');
    expect(exampleSite?.lastStatus).toBe('error');
    expect(exampleSite?.lastError).toBe('HTTP 500: db down');
  });
});
