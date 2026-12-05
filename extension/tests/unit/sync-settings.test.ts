import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  API_TOKEN_STORAGE_KEY,
  CLIENT_ID_STORAGE_KEY,
  DEFAULT_SYNC_INTERVAL_MINUTES,
  getOrCreateClientId,
  loadSyncSettings,
  normalizeApiToken,
  normalizeSyncIntervalMinutes,
  saveSyncSettings,
  serverOriginPermissionPattern,
} from '../../src/settings/sync-settings';

describe('sync-settings module', () => {
  let storageData: Record<string, unknown>;

  beforeEach(() => {
    storageData = {};
    vi.stubGlobal('chrome', {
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
          remove: vi.fn().mockImplementation((key: string) => {
            delete storageData[key];
            return Promise.resolve();
          }),
        },
      },
    });
  });

  it('auto-generates and persists a valid UUID client_id', async () => {
    const first = await getOrCreateClientId();
    expect(first).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i);

    const second = await getOrCreateClientId();
    expect(second).toBe(first);
    expect(storageData[CLIENT_ID_STORAGE_KEY]).toBe(first);
  });

  it('validates api tokens, intervals, and server permission patterns', () => {
    expect(normalizeApiToken('  cb_live_abc  ')).toBe('cb_live_abc');
    expect(() => normalizeApiToken('cb_live bad')).toThrow('whitespace');

    expect(normalizeSyncIntervalMinutes('15')).toBe(15);
    expect(() => normalizeSyncIntervalMinutes(0)).toThrow('between 1 and 1440');
    expect(() => normalizeSyncIntervalMinutes(1441)).toThrow('between 1 and 1440');
    expect(() => normalizeSyncIntervalMinutes('12.5')).toThrow('whole number');

    expect(serverOriginPermissionPattern('https://api.example.com:8443/v1/')).toBe('https://api.example.com/*');
  });

  it('saves and loads full sync settings cleanly', async () => {
    const saved = await saveSyncSettings({
      serverUrl: 'http://127.0.0.1:8080/',
      apiToken: '  cb_live_secret123  ',
      clientName: '  Linux-Chrome  ',
      syncIntervalMinutes: '10',
    });

    expect(saved.serverUrl).toBe('http://127.0.0.1:8080');
    expect(saved.apiToken).toBe('cb_live_secret123');
    expect(saved.clientName).toBe('Linux-Chrome');
    expect(saved.syncIntervalMinutes).toBe(10);
    expect(saved.clientId).toBeTruthy();

    const loaded = await loadSyncSettings();
    expect(loaded).toEqual(saved);

    // Clearing apiToken removes it from storage
    const cleared = await saveSyncSettings({
      serverUrl: 'http://127.0.0.1:8080',
      apiToken: '   ',
      clientName: 'Linux-Chrome',
      syncIntervalMinutes: DEFAULT_SYNC_INTERVAL_MINUTES,
    });
    expect(cleared.apiToken).toBe('');
    expect(storageData[API_TOKEN_STORAGE_KEY]).toBeUndefined();
  });
});
