import { getCandidateCookieDomains, type Site } from '../sites/site';
import { loadSites } from '../sites/site-store';

export interface SiteCookies {
  origin: string;
  cookies: chrome.cookies.Cookie[];
}

function serializePartitionKey(cookie: chrome.cookies.Cookie): string {
  const pk = cookie.partitionKey;
  if (!pk) return '';
  const topLevelSite = pk.topLevelSite ?? '';
  const crossSite = typeof pk.hasCrossSiteAncestor === 'boolean'
    ? String(pk.hasCrossSiteAncestor)
    : '';
  return `${topLevelSite}|${crossSite}`;
}

function cookieDedupKey(cookie: chrome.cookies.Cookie): string {
  return [
    cookie.domain,
    cookie.path || '/',
    cookie.name,
    cookie.storeId ?? '',
    serializePartitionKey(cookie),
  ].join('\0');
}

function isUnsupportedPartitionKeyError(error: unknown): boolean {
  const msg = error instanceof Error ? error.message : String(error ?? '');
  return /partitionKey|unexpected property/i.test(msg);
}

async function queryCookiesWithPartitionFallback(
  details: chrome.cookies.GetAllDetails,
): Promise<chrome.cookies.Cookie[]> {
  try {
    return await chrome.cookies.getAll({
      ...details,
      partitionKey: {},
    });
  } catch (error) {
    if (isUnsupportedPartitionKeyError(error)) {
      return await chrome.cookies.getAll(details);
    }
    throw error;
  }
}

/**
 * Reads all cookies for a specific website origin across candidate domains,
 * all paths, subdomains, and CHIPS partitions using chrome.cookies.getAll.
 * Never logs raw cookie values or credentials to the console.
 *
 * @param origin The website origin (e.g. "https://example.com").
 * @returns The deduplicated array of cookies retrieved for that site.
 */
export async function readSiteCookies(origin: string): Promise<chrome.cookies.Cookie[]> {
  if (!chrome?.cookies) {
    const errorMsg =
      'chrome.cookies API is unavailable. Please reload the extension at chrome://extensions (click the ↺ reload button on the CookieSync extension card) to enable the newly added "cookies" permission.';
    console.error(`[CookieSync] ${errorMsg}`);
    return [];
  }

  try {
    const deduped = new Map<string, chrome.cookies.Cookie>();
    const candidateDomains = getCandidateCookieDomains(origin);

    for (const domain of candidateDomains) {
      const batch = await queryCookiesWithPartitionFallback({ domain });
      for (const cookie of batch) {
        const key = cookieDedupKey(cookie);
        if (!deduped.has(key)) {
          deduped.set(key, cookie);
        }
      }
    }

    // Fallback query by origin URL to capture any cookie matching URL rules
    // when only narrower host permissions were previously granted.
    const urlBatch = await queryCookiesWithPartitionFallback({ url: origin });
    for (const cookie of urlBatch) {
      const key = cookieDedupKey(cookie);
      if (!deduped.has(key)) {
        deduped.set(key, cookie);
      }
    }

    const cookies = Array.from(deduped.values());
    console.log(`[CookieSync] Read ${cookies.length} cookie(s) for ${origin}`);
    return cookies;
  } catch (error) {
    console.error(`[CookieSync] Error reading cookies for ${origin}:`, error);
    return [];
  }
}

/**
 * Reads all cookies for every website in the website list using chrome.cookies.getAll.
 * Never logs raw cookie values to the console.
 *
 * @param sites Optional list of sites (or array of origins). If not provided,
 *              the saved website list is loaded from storage.
 * @returns An array of results containing origin and cookies for each site.
 */
export async function readSiteListCookies(
  sites?: Site[] | string[],
): Promise<SiteCookies[]> {
  if (!chrome?.cookies) {
    const errorMsg =
      'chrome.cookies API is unavailable. Please reload the extension at chrome://extensions (click the ↺ reload button on the CookieSync extension card) to enable the newly added "cookies" permission.';
    console.error(`[CookieSync] ${errorMsg}`);
    return [];
  }

  let targetSites: { origin: string }[];

  if (!sites) {
    targetSites = await loadSites();
  } else if (sites.length > 0 && typeof sites[0] === 'string') {
    targetSites = (sites as string[]).map((origin) => ({ origin }));
  } else {
    targetSites = sites as Site[];
  }

  console.log(`[CookieSync] Reading cookies for website list (${targetSites.length} site(s))...`);

  const results: SiteCookies[] = [];
  for (const site of targetSites) {
    const cookies = await readSiteCookies(site.origin);
    results.push({ origin: site.origin, cookies });
  }

  console.log(`[CookieSync] Completed cookie read for ${results.length} site(s).`);
  return results;
}

// Convenient aliases
export const readAllCookiesForSites = readSiteListCookies;
export const readWebsiteListCookies = readSiteListCookies;
