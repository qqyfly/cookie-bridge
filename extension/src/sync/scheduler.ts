import { readSiteCookies } from '../cookies/cookies';
import {
  DEFAULT_SYNC_INTERVAL_MINUTES,
  getOrCreateClientId,
  loadSyncSettings,
  serverOriginPermissionPattern,
} from '../settings/sync-settings';
import {
  allPermissionPatternsForSite,
  getRegistrableDomain,
  type Site,
} from '../sites/site';
import { loadSites, updateSiteSyncState } from '../sites/site-store';
import { extractSiteDomain, syncSiteCookies } from './client';

export const PERIODIC_ALARM_NAME = 'cookiesync-periodic-sync';
export const DEBOUNCE_ALARM_NAME = 'cookiesync-debounce-sync';
export const DIRTY_ORIGINS_STORAGE_KEY = 'cookiesync.dirtyOrigins';
export const DEFAULT_DEBOUNCE_MS = 4000;
const DEBOUNCE_FALLBACK_MINUTES = 0.5;

export interface SiteSyncOutcome {
  origin: string;
  status: 'synced' | 'unchanged' | 'error' | 'skipped';
  cookieCount?: number;
  error?: string;
}

export interface SyncRunResult {
  configured: boolean;
  message?: string;
  outcomes: SiteSyncOutcome[];
}

const inFlightByOrigin = new Map<string, Promise<SiteSyncOutcome>>();
let debounceTimer: ReturnType<typeof setTimeout> | undefined;

/**
 * Reports whether a cookie's domain attribute belongs to the site's registrable
 * domain or any of its subdomains (matching the "*://*.example.com/*" permission).
 */
export function matchesSiteDomain(cookieDomain: string, siteOriginOrHost: string): boolean {
  const normalizedCookie = cookieDomain.trim().replace(/^\.+|\.+$/g, '').toLowerCase();
  if (!normalizedCookie) return false;

  let baseDomain: string;
  try {
    baseDomain = getRegistrableDomain(extractSiteDomain(siteOriginOrHost));
  } catch {
    return false;
  }

  if (!baseDomain) return false;
  return normalizedCookie === baseDomain || normalizedCookie.endsWith(`.${baseDomain}`);
}

export async function configurePeriodicAlarm(intervalMinutes?: number): Promise<void> {
  if (!chrome?.alarms) return;

  let minutes = intervalMinutes;
  if (typeof minutes !== 'number' || !Number.isFinite(minutes) || minutes < 1) {
    const settings = await loadSyncSettings();
    minutes = settings.syncIntervalMinutes || DEFAULT_SYNC_INTERVAL_MINUTES;
  }

  await chrome.alarms.clear(PERIODIC_ALARM_NAME);
  chrome.alarms.create(PERIODIC_ALARM_NAME, {
    periodInMinutes: minutes,
  });
}

export async function markOriginsDirty(origins: string[]): Promise<void> {
  if (origins.length === 0) return;
  const existing = await readDirtyOrigins();
  const merged = Array.from(new Set([...existing, ...origins]));
  await chrome.storage.local.set({ [DIRTY_ORIGINS_STORAGE_KEY]: merged });
}

export async function consumeDirtyOrigins(): Promise<string[]> {
  const origins = await readDirtyOrigins();
  if (origins.length > 0) {
    await chrome.storage.local.set({ [DIRTY_ORIGINS_STORAGE_KEY]: [] });
  }
  return origins;
}

async function readDirtyOrigins(): Promise<string[]> {
  const raw = await chrome.storage.local.get(DIRTY_ORIGINS_STORAGE_KEY);
  const list = raw[DIRTY_ORIGINS_STORAGE_KEY];
  if (!Array.isArray(list)) return [];
  return list.filter((item): item is string => typeof item === 'string' && item.length > 0);
}

export async function handleCookieChanged(
  changeInfo: chrome.cookies.CookieChangeInfo,
  debounceMs = DEFAULT_DEBOUNCE_MS,
): Promise<string[]> {
  const cookieDomain = changeInfo?.cookie?.domain;
  if (!cookieDomain) return [];

  const sites = await loadSites();
  const matchedOrigins = sites
    .filter((site) => site.enabled && matchesSiteDomain(cookieDomain, site.origin))
    .map((site) => site.origin);

  if (matchedOrigins.length === 0) {
    return [];
  }

  await markOriginsDirty(matchedOrigins);
  scheduleDebouncedFlush(debounceMs);
  return matchedOrigins;
}

export function scheduleDebouncedFlush(debounceMs = DEFAULT_DEBOUNCE_MS): void {
  if (debounceTimer !== undefined) {
    clearTimeout(debounceTimer);
  }
  debounceTimer = setTimeout(() => {
    debounceTimer = undefined;
    void flushDirtySites();
  }, debounceMs);

  // Backup alarm in case the MV3 service worker suspends before setTimeout fires.
  if (chrome?.alarms) {
    chrome.alarms.create(DEBOUNCE_ALARM_NAME, {
      delayInMinutes: DEBOUNCE_FALLBACK_MINUTES,
    });
  }
}

export async function flushDirtySites(): Promise<SyncRunResult> {
  if (debounceTimer !== undefined) {
    clearTimeout(debounceTimer);
    debounceTimer = undefined;
  }
  if (chrome?.alarms) {
    await chrome.alarms.clear(DEBOUNCE_ALARM_NAME).catch(() => false);
  }

  const dirtyOrigins = await consumeDirtyOrigins();
  if (dirtyOrigins.length === 0) {
    return { configured: true, outcomes: [] };
  }
  return syncEnabledSites({ origins: dirtyOrigins });
}

export async function syncEnabledSites(options?: {
  origin?: string;
  origins?: string[];
}): Promise<SyncRunResult> {
  const settings = await loadSyncSettings();
  const clientId = settings.clientId || await getOrCreateClientId();

  if (!settings.serverUrl || !settings.apiToken) {
    return {
      configured: false,
      message: 'Configure Server URL and API Token in Settings first.',
      outcomes: [],
    };
  }

  if (chrome?.permissions?.contains) {
    const serverPattern = serverOriginPermissionPattern(settings.serverUrl);
    const hasServerPerm = await chrome.permissions.contains({ origins: [serverPattern] });
    if (!hasServerPerm) {
      return {
        configured: false,
        message: 'Server host permission has not been granted. Open Settings and save or test connection.',
        outcomes: [],
      };
    }
  }

  const allSites = await loadSites();
  const targetFilter = options?.origins
    ? new Set(options.origins)
    : options?.origin
      ? new Set([options.origin])
      : undefined;

  const targetSites = allSites.filter((site) => {
    if (!site.enabled) return false;
    if (targetFilter && !targetFilter.has(site.origin)) return false;
    return true;
  });

  const outcomes: SiteSyncOutcome[] = [];
  for (const site of targetSites) {
    const outcome = await runSerializedSiteSync(site, {
      serverUrl: settings.serverUrl,
      apiToken: settings.apiToken,
      clientId,
      clientName: settings.clientName,
    });
    outcomes.push(outcome);
  }

  return {
    configured: true,
    outcomes,
  };
}

function runSerializedSiteSync(
  site: Site,
  creds: { serverUrl: string; apiToken: string; clientId: string; clientName: string },
): Promise<SiteSyncOutcome> {
  const existing = inFlightByOrigin.get(site.origin);
  const nextRun = (existing ?? Promise.resolve(undefined))
    .catch(() => undefined)
    .then(() => syncSingleSite(site, creds));

  inFlightByOrigin.set(site.origin, nextRun);
  void nextRun.finally(() => {
    if (inFlightByOrigin.get(site.origin) === nextRun) {
      inFlightByOrigin.delete(site.origin);
    }
  });
  return nextRun;
}

async function syncSingleSite(
  site: Site,
  creds: { serverUrl: string; apiToken: string; clientId: string; clientName: string },
): Promise<SiteSyncOutcome> {
  try {
    if (chrome?.permissions?.contains) {
      let granted = false;
      for (const pattern of allPermissionPatternsForSite(site.origin)) {
        if (await chrome.permissions.contains({ origins: [pattern] })) {
          granted = true;
          break;
        }
      }
      if (!granted) {
        const msg = 'Site host permission not granted';
        await updateSiteSyncState(site.origin, {
          lastStatus: 'error',
          lastError: msg,
        });
        return { origin: site.origin, status: 'error', error: msg };
      }
    }

    if (!chrome?.cookies) {
      const msg = 'chrome.cookies API is unavailable';
      await updateSiteSyncState(site.origin, {
        lastStatus: 'error',
        lastError: msg,
      });
      return { origin: site.origin, status: 'error', error: msg };
    }

    const cookies = await readSiteCookies(site.origin);
    const resp = await syncSiteCookies({
      serverUrl: creds.serverUrl,
      apiToken: creds.apiToken,
      clientId: creds.clientId,
      clientName: creds.clientName,
      siteOrigin: site.origin,
      cookies,
    });

    const syncedAtMs = Date.parse(resp.server_synced_at) || Date.now();
    await updateSiteSyncState(site.origin, {
      lastSyncedAt: syncedAtMs,
      lastStatus: resp.status,
      lastCookieCount: resp.cookie_count,
      lastError: '',
    });

    return {
      origin: site.origin,
      status: resp.status,
      cookieCount: resp.cookie_count,
    };
  } catch (cause) {
    const message = cause instanceof Error ? cause.message : 'Sync failed';
    await updateSiteSyncState(site.origin, {
      lastStatus: 'error',
      lastError: message,
    }).catch(() => undefined);
    return {
      origin: site.origin,
      status: 'error',
      error: message,
    };
  }
}
