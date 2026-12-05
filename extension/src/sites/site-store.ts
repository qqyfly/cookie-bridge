import {
  allPermissionPatternsForSite,
  getRegistrableDomain,
  isSiteSyncStatus,
  siteOriginPermissionPattern,
  type Site,
  type SiteSyncStatus,
} from './site';
import { sortSitesNewestFirst } from './site-list';
import { loadServerUrl } from '../settings/server-url';
import { serverOriginPermissionPattern } from '../settings/sync-settings';

const STORAGE_KEY = 'cookiesync.sites';
const PENDING_SITE_KEY = 'cookiesync.pendingSite';
export const REMEMBERED_PERMISSIONS_KEY = 'cookiesync.rememberedPermissions';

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

export async function loadRememberedPermissionPatterns(): Promise<string[]> {
  const result = await chrome.storage.local.get(REMEMBERED_PERMISSIONS_KEY);
  const raw = result[REMEMBERED_PERMISSIONS_KEY] as unknown;
  if (!Array.isArray(raw)) return [];
  return Array.from(new Set(raw.filter((item): item is string => typeof item === 'string' && item.length > 0)));
}

export function shouldShowRegrantWarning(
  origin: string,
  rememberedPatterns: string[],
  isActiveGranted = false,
): boolean {
  if (!origin) return false;
  if (isActiveGranted) return true;
  const pattern = siteOriginPermissionPattern(origin);
  return rememberedPatterns.includes(pattern);
}

function mergeRememberedPatterns(existing: string[], pattern: string): string[] {
  if (!pattern || existing.includes(pattern)) {
    return existing;
  }
  return [...existing, pattern];
}

export async function finishPendingSite(site: Site, granted: boolean): Promise<Site[]> {
  const [currentSites, remembered] = await Promise.all([
    loadSites(),
    loadRememberedPermissionPatterns(),
  ]);
  const updated = granted
    ? sortSitesNewestFirst([
      ...currentSites.filter((candidate) => candidate.origin !== site.origin),
      { ...site, enabled: site.enabled ?? true },
    ])
    : currentSites;

  const nextRemembered = granted
    ? mergeRememberedPatterns(remembered, siteOriginPermissionPattern(site.origin))
    : remembered;

  await chrome.storage.local.set({
    [STORAGE_KEY]: updated,
    [PENDING_SITE_KEY]: null,
    [REMEMBERED_PERMISSIONS_KEY]: nextRemembered,
  });
  return updated;
}

function matchesOriginBaseDomain(permissionPattern: string, targetBaseDomain: string): boolean {
  if (!targetBaseDomain) return false;
  const hostMatch = permissionPattern.match(/^[^:]+:\/\/([^/]+)\//i);
  if (!hostMatch) return false;
  const rawHost = hostMatch[1].replace(/^\*\./, '');
  if (!rawHost || rawHost === '*') return false;
  return getRegistrableDomain(rawHost) === targetBaseDomain;
}

export async function removeSiteAndPermission(origin: string): Promise<Site[]> {
  const [currentSites, remembered] = await Promise.all([
    loadSites(),
    loadRememberedPermissionPatterns(),
  ]);
  const updated = currentSites.filter((site) => site.origin !== origin);
  const nextRemembered = mergeRememberedPatterns(remembered, siteOriginPermissionPattern(origin));

  await chrome.storage.local.set({
    [STORAGE_KEY]: updated,
    [REMEMBERED_PERMISSIONS_KEY]: nextRemembered,
  });

  if (chrome?.permissions?.remove) {
    const stillNeeded = new Set(
      updated.flatMap((site) => allPermissionPatternsForSite(site.origin)),
    );
    try {
      const serverUrl = await loadServerUrl();
      if (serverUrl) {
        stillNeeded.add(serverOriginPermissionPattern(serverUrl));
      }
    } catch {
      // Ignore malformed/absent serverUrl when revoking site permission
    }

    const candidatePatterns = allPermissionPatternsForSite(origin)
      .filter((pattern) => !stillNeeded.has(pattern));

    let toRemove = candidatePatterns;
    if (typeof chrome.permissions.getAll === 'function') {
      try {
        const granted = await chrome.permissions.getAll();
        const grantedOrigins = Array.isArray(granted?.origins) ? granted.origins : [];
        const baseDomain = getRegistrableDomain(origin);
        const remainingBaseDomains = new Set(
          updated.map((site) => getRegistrableDomain(site.origin)).filter(Boolean),
        );
        toRemove = grantedOrigins.filter((pattern) => {
          if (stillNeeded.has(pattern)) return false;
          if (candidatePatterns.includes(pattern)) return true;
          if (!remainingBaseDomains.has(baseDomain) && matchesOriginBaseDomain(pattern, baseDomain)) {
            return true;
          }
          return false;
        });
      } catch {
        toRemove = candidatePatterns;
      }
    }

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
