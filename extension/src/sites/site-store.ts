import {
  allPermissionPatternsForSite,
  isSiteSyncStatus,
  type Site,
  type SiteSyncStatus,
} from './site';
import { sortSitesNewestFirst } from './site-list';

const STORAGE_KEY = 'cookiesync.sites';
const PENDING_SITE_KEY = 'cookiesync.pendingSite';

export type SiteSyncStatePatch = {
  lastSyncedAt?: number;
  lastStatus?: SiteSyncStatus;
  lastCookieCount?: number;
  lastError?: string;
};

export async function loadSites(): Promise<Site[]> {
  const result = await chrome.storage.local.get(STORAGE_KEY);
  const rawSites = result[STORAGE_KEY] as unknown;
  if (!Array.isArray(rawSites)) return [];
  const normalized = rawSites
    .map(normalizeStoredSite)
    .filter((site): site is Site => site !== undefined);
  return sortSitesNewestFirst(normalized);
}

export async function saveSites(sites: Site[]): Promise<void> {
  await chrome.storage.local.set({ [STORAGE_KEY]: sites });
}

export async function savePendingSite(site: Site): Promise<void> {
  await chrome.storage.local.set({ [PENDING_SITE_KEY]: site });
}

export async function loadPendingSite(): Promise<Site | undefined> {
  const result = await chrome.storage.local.get(PENDING_SITE_KEY);
  return normalizeStoredSite(result[PENDING_SITE_KEY]);
}

export async function finishPendingSite(site: Site, granted: boolean): Promise<Site[]> {
  const currentSites = await loadSites();
  const updated = granted
    ? sortSitesNewestFirst([
      ...currentSites.filter((candidate) => candidate.origin !== site.origin),
      { ...site, enabled: site.enabled ?? true },
    ])
    : currentSites;

  await chrome.storage.local.set({
    [STORAGE_KEY]: updated,
    [PENDING_SITE_KEY]: null,
  });
  return updated;
}

export async function removeSiteAndPermission(origin: string): Promise<Site[]> {
  const currentSites = await loadSites();
  const updated = currentSites.filter((site) => site.origin !== origin);
  await saveSites(updated);
  if (chrome?.permissions?.remove) {
    const stillNeeded = new Set(
      updated.flatMap((site) => allPermissionPatternsForSite(site.origin)),
    );
    const toRemove = allPermissionPatternsForSite(origin)
      .filter((pattern) => !stillNeeded.has(pattern));
    if (toRemove.length > 0) {
      await chrome.permissions.remove({ origins: toRemove });
    }
  }
  return updated;
}

export async function setSiteEnabled(origin: string, enabled: boolean): Promise<Site[]> {
  const currentSites = await loadSites();
  const updated = currentSites.map((site) => (
    site.origin === origin ? { ...site, enabled } : site
  ));
  await saveSites(updated);
  return updated;
}

export async function updateSiteSyncState(origin: string, patch: SiteSyncStatePatch): Promise<Site[]> {
  const currentSites = await loadSites();
  const updated = currentSites.map((site) => {
    if (site.origin !== origin) return site;
    const next: Site = { ...site };
    if (patch.lastSyncedAt !== undefined) next.lastSyncedAt = patch.lastSyncedAt;
    if (patch.lastStatus !== undefined) next.lastStatus = patch.lastStatus;
    if (patch.lastCookieCount !== undefined) next.lastCookieCount = patch.lastCookieCount;
    if (patch.lastError !== undefined) {
      if (patch.lastError) {
        next.lastError = patch.lastError;
      } else {
        delete next.lastError;
      }
    } else if (patch.lastStatus && patch.lastStatus !== 'error') {
      delete next.lastError;
    }
    return next;
  });
  await saveSites(updated);
  return updated;
}

export function normalizeStoredSite(value: unknown): Site | undefined {
  if (!value || typeof value !== 'object') return undefined;
  const candidate = value as Partial<Site>;
  if (typeof candidate.origin !== 'string' || typeof candidate.addedAt !== 'number') {
    return undefined;
  }

  const site: Site = {
    origin: candidate.origin,
    addedAt: candidate.addedAt,
    enabled: typeof candidate.enabled === 'boolean' ? candidate.enabled : true,
  };

  if (typeof candidate.lastSyncedAt === 'number' && Number.isFinite(candidate.lastSyncedAt)) {
    site.lastSyncedAt = candidate.lastSyncedAt;
  }
  if (isSiteSyncStatus(candidate.lastStatus)) {
    site.lastStatus = candidate.lastStatus;
  }
  if (typeof candidate.lastCookieCount === 'number' && Number.isFinite(candidate.lastCookieCount)) {
    site.lastCookieCount = candidate.lastCookieCount;
  }
  if (typeof candidate.lastError === 'string' && candidate.lastError.length > 0) {
    site.lastError = candidate.lastError;
  }

  return site;
}
