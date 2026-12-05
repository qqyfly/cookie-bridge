import { loadServerUrl, normalizeServerUrl, saveServerUrl } from './server-url';

export const API_TOKEN_STORAGE_KEY = 'cookiesync.apiToken';
export const CLIENT_ID_STORAGE_KEY = 'cookiesync.clientId';
export const CLIENT_NAME_STORAGE_KEY = 'cookiesync.clientName';
export const SYNC_INTERVAL_STORAGE_KEY = 'cookiesync.syncIntervalMinutes';

export const DEFAULT_SYNC_INTERVAL_MINUTES = 30;
export const MIN_SYNC_INTERVAL_MINUTES = 1;
export const MAX_SYNC_INTERVAL_MINUTES = 1440;

const UUID_REGEX = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;

export interface SyncSettings {
  serverUrl: string;
  apiToken: string;
  clientId: string;
  clientName: string;
  syncIntervalMinutes: number;
}

export interface SaveSyncSettingsInput {
  serverUrl: string;
  apiToken: string;
  clientName: string;
  syncIntervalMinutes: number | string;
}

export function generateClientId(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

export async function getOrCreateClientId(): Promise<string> {
  const result = await chrome.storage.local.get(CLIENT_ID_STORAGE_KEY);
  const existing = result[CLIENT_ID_STORAGE_KEY];
  if (typeof existing === 'string' && UUID_REGEX.test(existing.trim())) {
    return existing.trim();
  }
  const created = generateClientId();
  await chrome.storage.local.set({ [CLIENT_ID_STORAGE_KEY]: created });
  return created;
}

export function normalizeApiToken(input: string): string {
  const token = input.trim();
  if (!token) return '';
  if (/\s/.test(token)) {
    throw new Error('The API token must not contain whitespace.');
  }
  return token;
}

export function normalizeClientName(input: string): string {
  return input.trim().slice(0, 128);
}

export function normalizeSyncIntervalMinutes(input: number | string): number {
  const parsed = typeof input === 'number' ? input : Number(String(input).trim());
  if (!Number.isFinite(parsed) || !Number.isInteger(parsed)) {
    throw new Error(`Sync interval must be a whole number between ${MIN_SYNC_INTERVAL_MINUTES} and ${MAX_SYNC_INTERVAL_MINUTES} minutes.`);
  }
  if (parsed < MIN_SYNC_INTERVAL_MINUTES || parsed > MAX_SYNC_INTERVAL_MINUTES) {
    throw new Error(`Sync interval must be between ${MIN_SYNC_INTERVAL_MINUTES} and ${MAX_SYNC_INTERVAL_MINUTES} minutes.`);
  }
  return parsed;
}

export function serverOriginPermissionPattern(serverUrl: string): string {
  const normalized = normalizeServerUrl(serverUrl);
  if (!normalized) {
    throw new Error('Enter a server URL first.');
  }
  const url = new URL(normalized);
  return `${url.protocol}//${url.hostname}/*`;
}

export async function loadSyncSettings(): Promise<SyncSettings> {
  const [serverUrl, clientId, raw] = await Promise.all([
    loadServerUrl(),
    getOrCreateClientId(),
    chrome.storage.local.get([
      API_TOKEN_STORAGE_KEY,
      CLIENT_NAME_STORAGE_KEY,
      SYNC_INTERVAL_STORAGE_KEY,
    ]),
  ]);

  const rawToken = raw[API_TOKEN_STORAGE_KEY];
  const rawName = raw[CLIENT_NAME_STORAGE_KEY];
  const rawInterval = raw[SYNC_INTERVAL_STORAGE_KEY];

  let syncIntervalMinutes = DEFAULT_SYNC_INTERVAL_MINUTES;
  if (typeof rawInterval === 'number' && Number.isInteger(rawInterval)
    && rawInterval >= MIN_SYNC_INTERVAL_MINUTES && rawInterval <= MAX_SYNC_INTERVAL_MINUTES) {
    syncIntervalMinutes = rawInterval;
  }

  return {
    serverUrl,
    apiToken: typeof rawToken === 'string' ? rawToken : '',
    clientId,
    clientName: typeof rawName === 'string' ? rawName : '',
    syncIntervalMinutes,
  };
}

export async function saveSyncSettings(input: SaveSyncSettingsInput): Promise<SyncSettings> {
  const serverUrl = normalizeServerUrl(input.serverUrl);
  const apiToken = normalizeApiToken(input.apiToken);
  const clientName = normalizeClientName(input.clientName);
  const syncIntervalMinutes = normalizeSyncIntervalMinutes(input.syncIntervalMinutes);
  const clientId = await getOrCreateClientId();

  await saveServerUrl(serverUrl);

  const updates: Record<string, unknown> = {
    [CLIENT_NAME_STORAGE_KEY]: clientName,
    [SYNC_INTERVAL_STORAGE_KEY]: syncIntervalMinutes,
  };
  if (apiToken) {
    updates[API_TOKEN_STORAGE_KEY] = apiToken;
  } else {
    await chrome.storage.local.remove(API_TOKEN_STORAGE_KEY);
  }
  await chrome.storage.local.set(updates);

  return {
    serverUrl,
    apiToken,
    clientId,
    clientName,
    syncIntervalMinutes,
  };
}
