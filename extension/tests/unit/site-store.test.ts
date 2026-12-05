import { beforeEach, describe, expect, it, vi } from 'vitest';
import { createSite } from '../../src/sites/site';
import {
  finishPendingSite,
  loadRememberedPermissionPatterns,
  loadSites,
  REMEMBERED_PERMISSIONS_KEY,
  removeSiteAndPermission,
  setSiteEnabled,
  shouldShowRegrantWarning,
  updateSiteSyncState,
} from '../../src/sites/site-store';

describe('site-store module', () => {
  let storageData: Record<string, unknown>;
  let removePermissionMock: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    storageData = {};
    removePermissionMock = vi.fn().mockResolvedValue(true);

    vi.stubGlobal('chrome', {
      storage: {
        local: {
          get: vi.fn().mockImplementation((key: string) =>
            Promise.resolve({ [key]: storageData[key] }),
          ),
          set: vi.fn().mockImplementation((items: Record<string, unknown>) => {
            Object.assign(storageData, items);
            return Promise.resolve();
          }),
        },
      },
      permissions: {
        remove: removePermissionMock,
      },
    });
  });

  it('normalizes legacy site records without enabled field to enabled=true', async () => {
    storageData['cookiesync.sites'] = [
      { origin: 'https://legacy.example', addedAt: 100 },
      {
        origin: 'https://modern.example',
        addedAt: 200,
        enabled: false,
        lastSyncedAt: 250,
        lastStatus: 'synced',
        lastCookieCount: 4,
      },
    ];

    const sites = await loadSites();
    expect(sites).toEqual([
      {
        origin: 'https://modern.example',
        addedAt: 200,
        enabled: false,
        lastSyncedAt: 250,
        lastStatus: 'synced',
        lastCookieCount: 4,
      },
      {
        origin: 'https://legacy.example',
        addedAt: 100,
        enabled: true,
      },
    ]);
  });

  it('removeSiteAndPermission removes stored site, revokes permissions, and remembers domain pattern', async () => {
    storageData['cookiesync.sites'] = [
      createSite('https://keep.example', 100),
      createSite('https://remove.example', 200),
    ];

    const updated = await removeSiteAndPermission('https://remove.example');
    expect(updated.map((s) => s.origin)).toEqual(['https://keep.example']);
    expect(removePermissionMock).toHaveBeenCalledWith({
      origins: ['*://*.remove.example/*', 'https://remove.example/*'],
    });
    expect(await loadRememberedPermissionPatterns()).toEqual(['*://*.remove.example/*']);
    expect(shouldShowRegrantWarning('https://sub.remove.example', await loadRememberedPermissionPatterns())).toBe(true);
    expect(shouldShowRegrantWarning('https://brandnew.example', await loadRememberedPermissionPatterns())).toBe(false);
  });

  it('removeSiteAndPermission uses permissions.getAll() to strip active domain grants while preserving serverUrl', async () => {
    storageData['cookiesync.sites'] = [
      createSite('https://www.remove.example', 200),
    ];
    storageData['cookiesync.serverUrl'] = 'https://api.remove.example';

    const getAllMock = vi.fn().mockResolvedValue({
      origins: [
        '*://*.remove.example/*',
        'http://old.remove.example/*',
        'https://api.remove.example/*',
        '*://*.unrelated.example/*',
      ],
    });
    vi.stubGlobal('chrome', {
      storage: {
        local: {
          get: vi.fn().mockImplementation((key: string) =>
            Promise.resolve({ [key]: storageData[key] }),
          ),
          set: vi.fn().mockImplementation((items: Record<string, unknown>) => {
            Object.assign(storageData, items);
            return Promise.resolve();
          }),
        },
      },
      permissions: {
        getAll: getAllMock,
        remove: removePermissionMock,
      },
    });

    await removeSiteAndPermission('https://www.remove.example');
    expect(getAllMock).toHaveBeenCalledTimes(1);
    expect(removePermissionMock).toHaveBeenCalledWith({
      origins: ['*://*.remove.example/*', 'http://old.remove.example/*'],
    });
  });

  it('removeSiteAndPermission keeps shared wildcard permission when another subdomain remains', async () => {
    storageData['cookiesync.sites'] = [
      createSite('https://www.example.com', 100),
      createSite('https://app.example.com', 200),
    ];

    const updated = await removeSiteAndPermission('https://app.example.com');
    expect(updated.map((s) => s.origin)).toEqual(['https://www.example.com']);
    expect(removePermissionMock).toHaveBeenCalledWith({
      origins: ['https://app.example.com/*'],
    });
  });

  it('toggles site enabled flag and updates sync state metadata', async () => {
    storageData['cookiesync.sites'] = [createSite('https://app.example', 100)];

    const paused = await setSiteEnabled('https://app.example', false);
    expect(paused[0].enabled).toBe(false);

    const errored = await updateSiteSyncState('https://app.example', {
      lastStatus: 'error',
      lastError: '401 unauthorized',
    });
    expect(errored[0].lastStatus).toBe('error');
    expect(errored[0].lastError).toBe('401 unauthorized');

    const synced = await updateSiteSyncState('https://app.example', {
      lastStatus: 'synced',
      lastSyncedAt: 999,
      lastCookieCount: 5,
    });
    expect(synced[0].lastStatus).toBe('synced');
    expect(synced[0].lastSyncedAt).toBe(999);
    expect(synced[0].lastCookieCount).toBe(5);
    expect(synced[0].lastError).toBeUndefined();
  });

  it('finishPendingSite preserves enabled=true and records remembered permission only when granted', async () => {
    const denied = createSite('https://denied.example', 250);
    await finishPendingSite(denied, false);
    expect(storageData[REMEMBERED_PERMISSIONS_KEY]).toEqual([]);
    expect(shouldShowRegrantWarning('https://denied.example', [])).toBe(false);

    const pending = createSite('https://new.example', 300);
    const updated = await finishPendingSite(pending, true);
    expect(updated).toEqual([
      { origin: 'https://new.example', addedAt: 300, enabled: true },
    ]);
    expect(storageData['cookiesync.pendingSite']).toBeNull();
    expect(storageData[REMEMBERED_PERMISSIONS_KEY]).toEqual(['*://*.new.example/*']);
    expect(shouldShowRegrantWarning('https://other.example', ['*://*.new.example/*'], true)).toBe(true);
  });
});
