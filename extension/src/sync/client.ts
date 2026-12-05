import { normalizeServerUrl } from '../settings/server-url';
import { getRegistrableDomain } from '../sites/site';

export interface SyncCookiePartitionKey {
  top_level_site?: string;
  has_cross_site_ancestor?: boolean;
}

export interface SyncCookiePayload {
  name: string;
  value: string;
  domain: string;
  path: string;
  expiration_date?: number;
  http_only: boolean;
  secure: boolean;
  same_site: string;
  host_only: boolean;
  session: boolean;
  partition_key?: SyncCookiePartitionKey;
}

export interface SyncCookiesRequest {
  client_id: string;
  client_name: string;
  site_domain: string;
  synced_at: string;
  cookies: SyncCookiePayload[];
}

export interface SyncCookiesResponse {
  status: 'synced' | 'unchanged';
  site_domain: string;
  client_id: string;
  cookie_count: number;
  content_hash: string;
  server_synced_at: string;
}

export interface VerifyAuthResponse {
  authenticated: boolean;
  user_id: string;
  token_id: string;
  token_name: string;
  scopes: string[];
  allowed_sites?: string[];
}

export interface SyncSiteParams {
  serverUrl: string;
  apiToken: string;
  clientId: string;
  clientName: string;
  siteOrigin: string;
  cookies: chrome.cookies.Cookie[];
  syncedAt?: Date;
}

export type FetchLike = (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>;

/**
 * Extracts and normalizes the bare hostname from an origin or host string
 * (e.g. "https://Example.COM:8443/path" -> "example.com").
 */
export function extractSiteDomain(originOrHost: string): string {
  const trimmed = originOrHost.trim();
  if (!trimmed) {
    throw new Error('Site domain is required.');
  }

  let hostname: string;
  if (/^[a-z][a-z\d+.-]*:\/\//i.test(trimmed)) {
    hostname = new URL(trimmed).hostname;
  } else {
    hostname = new URL(`https://${trimmed}`).hostname;
  }

  const normalized = hostname.toLowerCase().replace(/^\.+|\.+$/g, '');
  if (!normalized || /[\s/\\:@?&#]/.test(normalized)) {
    throw new Error(`Invalid site domain: ${originOrHost}`);
  }
  return normalized;
}

/**
 * Resolves the canonical server-side site_domain bucket for an authorized origin
 * (e.g. "https://www.example.com" -> "example.com", "https://app.example.co.uk" -> "example.co.uk").
 */
export function resolveSiteDomain(originOrHost: string): string {
  const host = extractSiteDomain(originOrHost);
  return getRegistrableDomain(host) || host;
}

/**
 * Converts Chrome's camelCase cookie object into the snake_case payload expected by Go.
 */
export function mapChromeCookieToPayload(cookie: chrome.cookies.Cookie): SyncCookiePayload {
  const payload: SyncCookiePayload = {
    name: cookie.name,
    value: cookie.value,
    domain: cookie.domain,
    path: cookie.path || '/',
    http_only: Boolean(cookie.httpOnly),
    secure: Boolean(cookie.secure),
    same_site: cookie.sameSite || 'unspecified',
    host_only: Boolean(cookie.hostOnly),
    session: Boolean(cookie.session),
  };

  if (typeof cookie.expirationDate === 'number' && Number.isFinite(cookie.expirationDate) && cookie.expirationDate > 0) {
    payload.expiration_date = cookie.expirationDate;
  }

  if (cookie.partitionKey) {
    const pk: SyncCookiePartitionKey = {};
    if (typeof cookie.partitionKey.topLevelSite === 'string' && cookie.partitionKey.topLevelSite) {
      pk.top_level_site = cookie.partitionKey.topLevelSite;
    }
    if (typeof cookie.partitionKey.hasCrossSiteAncestor === 'boolean') {
      pk.has_cross_site_ancestor = cookie.partitionKey.hasCrossSiteAncestor;
    }
    if (pk.top_level_site !== undefined || pk.has_cross_site_ancestor !== undefined) {
      payload.partition_key = pk;
    }
  }

  return payload;
}

export function buildSyncCookiesRequest(params: Omit<SyncSiteParams, 'serverUrl' | 'apiToken'>): SyncCookiesRequest {
  return {
    client_id: params.clientId.trim(),
    client_name: params.clientName.trim(),
    site_domain: resolveSiteDomain(params.siteOrigin),
    synced_at: (params.syncedAt ?? new Date()).toISOString(),
    cookies: params.cookies.map(mapChromeCookieToPayload),
  };
}

export async function verifyConnection(
  serverUrl: string,
  apiToken: string,
  fetchImpl: FetchLike = fetch,
): Promise<VerifyAuthResponse> {
  const baseUrl = requireConfiguredServerUrl(serverUrl);
  const token = requireConfiguredToken(apiToken);

  const response = await fetchImpl(`${baseUrl}/api/v1/auth/verify`, {
    method: 'GET',
    headers: {
      Authorization: `Bearer ${token}`,
    },
  });

  if (!response.ok) {
    throw new Error(await readSafeErrorMessage(response, 'Connection verification failed'));
  }

  return (await response.json()) as VerifyAuthResponse;
}

export async function syncSiteCookies(
  params: SyncSiteParams,
  fetchImpl: FetchLike = fetch,
): Promise<SyncCookiesResponse> {
  const baseUrl = requireConfiguredServerUrl(params.serverUrl);
  const token = requireConfiguredToken(params.apiToken);
  const payload = buildSyncCookiesRequest(params);

  const response = await fetchImpl(`${baseUrl}/api/v1/sync/cookies`, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${token}`,
      'Content-Type': 'application/json',
    },
    body: JSON.stringify(payload),
  });

  if (!response.ok) {
    throw new Error(await readSafeErrorMessage(response, `Sync failed for ${payload.site_domain}`));
  }

  return (await response.json()) as SyncCookiesResponse;
}

function requireConfiguredServerUrl(serverUrl: string): string {
  const normalized = normalizeServerUrl(serverUrl);
  if (!normalized) {
    throw new Error('Server URL is not configured.');
  }
  return normalized;
}

function requireConfiguredToken(apiToken: string): string {
  const trimmed = apiToken.trim();
  if (!trimmed) {
    throw new Error('API token is not configured.');
  }
  return trimmed;
}

async function readSafeErrorMessage(response: Response, fallback: string): Promise<string> {
  try {
    const data = (await response.json()) as { error?: unknown; message?: unknown };
    if (typeof data?.message === 'string' && data.message.trim()) {
      return `HTTP ${response.status}: ${data.message.trim()}`;
    }
    if (typeof data?.error === 'string' && data.error.trim()) {
      return `HTTP ${response.status}: ${data.error.trim()}`;
    }
  } catch {
    // Ignore non-JSON error bodies
  }
  return `${fallback} (HTTP ${response.status})`;
}
