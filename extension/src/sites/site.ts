export type SiteSyncStatus = 'synced' | 'unchanged' | 'error';

export interface Site {
  origin: string;
  addedAt: number;
  enabled: boolean;
  lastSyncedAt?: number;
  lastStatus?: SiteSyncStatus;
  lastCookieCount?: number;
  lastError?: string;
}

const TWO_LABEL_PUBLIC_SUFFIXES = new Set([
  'ac.uk', 'co.uk', 'gov.uk', 'ltd.uk', 'me.uk', 'net.uk', 'org.uk', 'plc.uk',
  'com.cn', 'edu.cn', 'gov.cn', 'net.cn', 'org.cn',
  'com.hk', 'edu.hk', 'gov.hk', 'net.hk', 'org.hk',
  'com.tw', 'idv.tw', 'net.tw', 'org.tw',
  'com.au', 'edu.au', 'gov.au', 'net.au', 'org.au',
  'co.jp', 'ne.jp', 'or.jp', 'ac.jp', 'ad.jp',
  'co.kr', 'ne.kr', 'or.kr', 're.kr',
  'com.sg', 'edu.sg', 'gov.sg', 'net.sg', 'org.sg',
  'com.br', 'net.br', 'org.br',
  'com.mx', 'co.in', 'net.in', 'org.in', 'co.nz', 'org.nz',
]);

export function createSite(origin: string, addedAt = Date.now()): Site {
  return {
    origin,
    addedAt,
    enabled: true,
  };
}

export function isSiteSyncStatus(value: unknown): value is SiteSyncStatus {
  return value === 'synced' || value === 'unchanged' || value === 'error';
}

export function normalizeSiteUrl(input: string): string {
  const candidate = input.trim();
  if (!candidate) {
    throw new Error('Enter a website address.');
  }

  let url: URL;
  try {
    const hasScheme = /^[a-z][a-z\d+.-]*:\/\//i.test(candidate)
      || (/^[a-z][a-z\d+.-]*:/i.test(candidate) && !/^[a-z][a-z\d+.-]*:\d+(?:\/|$)/i.test(candidate));
    url = new URL(hasScheme ? candidate : `https://${candidate}`);
  } catch {
    throw new Error('Enter a valid website address, such as https://example.com.');
  }

  if (url.protocol !== 'https:' && url.protocol !== 'http:') {
    throw new Error('Only HTTP and HTTPS websites can be added.');
  }
  if (url.username || url.password) {
    throw new Error('Website addresses must not contain a username or password.');
  }
  if (!url.hostname || url.hostname.includes(' ')) {
    throw new Error('Enter a valid website hostname.');
  }

  return url.origin;
}

function normalizeHostOnly(hostOrOrigin: string): string {
  const trimmed = hostOrOrigin.trim();
  let host = trimmed;
  if (/^[a-z][a-z\d+.-]*:\/\//i.test(trimmed)) {
    host = new URL(trimmed).hostname;
  } else if (trimmed.includes('/')) {
    host = new URL(`https://${trimmed}`).hostname;
  }
  return host.toLowerCase().replace(/^\[|\]$/g, '').replace(/^\.+|\.+$/g, '');
}

function isIPOrSingleLabelHost(hostname: string): boolean {
  if (!hostname.includes('.')) return true; // e.g. localhost
  if (hostname.includes(':')) return true; // IPv6
  return /^\d{1,3}(?:\.\d{1,3}){3}$/.test(hostname); // IPv4
}

/**
 * Resolves the registrable base domain for a host/origin (e.g.
 * "https://app.example.com" -> "example.com", "shop.example.co.uk" -> "example.co.uk").
 */
export function getRegistrableDomain(hostOrOrigin: string): string {
  const host = normalizeHostOnly(hostOrOrigin);
  if (!host) return '';
  if (isIPOrSingleLabelHost(host)) {
    return host;
  }

  const parts = host.split('.').filter(Boolean);
  if (parts.length <= 2) {
    return parts.join('.');
  }

  const lastTwo = `${parts[parts.length - 2]}.${parts[parts.length - 1]}`;
  if (TWO_LABEL_PUBLIC_SUFFIXES.has(lastTwo) && parts.length >= 3) {
    return parts.slice(-3).join('.');
  }
  return parts.slice(-2).join('.');
}

/**
 * Splits a site origin or host into candidate domains ordered from most specific
 * to the registrable base domain (e.g. "https://a.b.example.com" -> ["a.b.example.com", "b.example.com", "example.com"]).
 */
export function getCandidateCookieDomains(originOrHost: string): string[] {
  const host = normalizeHostOnly(originOrHost);
  if (!host) return [];
  if (isIPOrSingleLabelHost(host)) {
    return [host];
  }

  const base = getRegistrableDomain(host);
  const parts = host.split('.').filter(Boolean);
  const basePartsCount = base.split('.').filter(Boolean).length;

  const candidates: string[] = [];
  for (let i = 0; i <= parts.length - basePartsCount; i += 1) {
    const candidate = parts.slice(i).join('.');
    if (candidate && !candidates.includes(candidate)) {
      candidates.push(candidate);
    }
  }
  if (base && !candidates.includes(base)) {
    candidates.push(base);
  }
  return candidates;
}

export function exactOriginPermissionPattern(origin: string): string {
  const url = new URL(origin);
  return `${url.protocol}//${url.hostname}/*`;
}

/**
 * Returns the host permission pattern covering the entire site domain and its
 * subdomains over HTTP and HTTPS (e.g. "https://www.example.com" -> "*://*.example.com/*").
 */
export function siteOriginPermissionPattern(origin: string): string {
  const url = new URL(origin);
  const host = url.hostname.toLowerCase().replace(/^\.+|\.+$/g, '');
  if (isIPOrSingleLabelHost(host.replace(/^\[|\]$/g, ''))) {
    return `*://${host}/*`;
  }
  const baseDomain = getRegistrableDomain(host);
  return `*://*.${baseDomain}/*`;
}

export function allPermissionPatternsForSite(origin: string): string[] {
  const wildcard = siteOriginPermissionPattern(origin);
  const exact = exactOriginPermissionPattern(origin);
  return wildcard === exact ? [wildcard] : [wildcard, exact];
}
