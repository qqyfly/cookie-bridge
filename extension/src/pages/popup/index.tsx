import { useEffect, useState } from 'react';
import { createRoot } from 'react-dom/client';
import { createSite, normalizeSiteUrl, siteOriginPermissionPattern, type Site } from '../../sites/site';
import {
  finishPendingSite,
  loadPendingSite,
  loadRememberedPermissionPatterns,
  loadSites,
  REMEMBERED_PERMISSIONS_KEY,
  removeSiteAndPermission,
  savePendingSite,
  shouldShowRegrantWarning,
} from '../../sites/site-store';
import { loadSyncSettings } from '../../settings/sync-settings';
import { readSiteCookies, readSiteListCookies } from '../../cookies/cookies';
import type { SyncRunResult } from '../../sync/scheduler';
import './popup.css';

// Expose safe helpers on window for DevTools console testing
Object.assign(window, { readSiteListCookies, readSiteCookies });

function formatSiteMeta(site: Site): string {
  if (!site.enabled) return 'Paused';
  if (site.lastStatus === 'error') return site.lastError ? `Error: ${site.lastError}` : 'Sync error';
  if (site.lastStatus === 'synced' || site.lastStatus === 'unchanged') {
    const countPart = typeof site.lastCookieCount === 'number' ? `${site.lastCookieCount} cookies` : site.lastStatus;
    return `${site.lastStatus} · ${countPart}`;
  }
  return 'Active';
}

function Popup() {
  const [sites, setSites] = useState<Site[]>([]);
  const [rememberedPatterns, setRememberedPatterns] = useState<string[]>([]);
  const [currentSite, setCurrentSite] = useState('');
  const [currentSitePreAuthorized, setCurrentSitePreAuthorized] = useState(false);
  const [regrantConfirmOrigin, setRegrantConfirmOrigin] = useState<string | null>(null);
  const [configured, setConfigured] = useState(false);
  const [syncInterval, setSyncInterval] = useState(30);
  const [error, setError] = useState('');
  const [syncMessage, setSyncMessage] = useState('');
  const [loaded, setLoaded] = useState(false);
  const [adding, setAdding] = useState(false);
  const [syncing, setSyncing] = useState(false);

  useEffect(() => {
    let active = true;

    const refreshSites = () => {
      void loadSites().then((nextSites) => {
        if (active) setSites(nextSites);
      });
    };

    const refreshRemembered = () => {
      void loadRememberedPermissionPatterns().then((patterns) => {
        if (active) setRememberedPatterns(patterns);
      });
    };

    const refreshSettings = () => {
      void loadSyncSettings().then((settings) => {
        if (active) {
          setConfigured(Boolean(settings.serverUrl && settings.apiToken));
          setSyncInterval(settings.syncIntervalMinutes);
        }
      });
    };

    void (async () => {
      try {
        let storedSites = await loadSites();
        const pendingSite = await loadPendingSite();
        if (pendingSite) {
          const permissionPattern = siteOriginPermissionPattern(pendingSite.origin);
          const granted = await chrome.permissions.contains({ origins: [permissionPattern] });
          storedSites = await finishPendingSite(pendingSite, granted);
          if (granted) {
            void triggerSyncNow(pendingSite.origin);
          }
        }
        const [settings, remembered] = await Promise.all([
          loadSyncSettings(),
          loadRememberedPermissionPatterns(),
        ]);
        if (active) {
          setSites(storedSites);
          setRememberedPatterns(remembered);
          setConfigured(Boolean(settings.serverUrl && settings.apiToken));
          setSyncInterval(settings.syncIntervalMinutes);
        }
      } catch {
        if (active) setError('Could not load the saved website list.');
      } finally {
        if (active) setLoaded(true);
      }
    })();

    const onStorageChanged = (changes: { [key: string]: chrome.storage.StorageChange }, area: string) => {
      if (area !== 'local') return;
      if (changes['cookiesync.sites']) refreshSites();
      if (changes[REMEMBERED_PERMISSIONS_KEY]) refreshRemembered();
      if (changes['cookiesync.serverUrl'] || changes['cookiesync.apiToken'] || changes['cookiesync.syncIntervalMinutes']) {
        refreshSettings();
      }
    };

    chrome.storage.onChanged.addListener(onStorageChanged);
    return () => {
      active = false;
      chrome.storage.onChanged.removeListener(onStorageChanged);
    };
  }, []);

  useEffect(() => {
    void chrome.tabs.query({ active: true, currentWindow: true }).then(([tab]) => {
      if (tab?.url) {
        try {
          setCurrentSite(normalizeSiteUrl(tab.url));
        } catch {
          setCurrentSite('');
        }
      }
    });
  }, []);

  useEffect(() => {
    let active = true;
    if (!currentSite) {
      setCurrentSitePreAuthorized(false);
      return () => {
        active = false;
      };
    }

    const pattern = siteOriginPermissionPattern(currentSite);
    void chrome.permissions.contains({ origins: [pattern] })
      .then((contains) => {
        if (active) setCurrentSitePreAuthorized(contains);
      })
      .catch(() => {
        if (active) setCurrentSitePreAuthorized(false);
      });

    return () => {
      active = false;
    };
  }, [currentSite, sites]);

  async function triggerSyncNow(origin?: string) {
    setError('');
    setSyncMessage('');
    setSyncing(true);
    try {
      const response = (await chrome.runtime.sendMessage({
        type: 'SYNC_NOW',
        ...(origin ? { origin } : {}),
      })) as { success?: boolean; result?: SyncRunResult; error?: string } | undefined;

      if (!response?.success) {
        setError(response?.error || 'Could not contact background sync worker.');
        return;
      }

      const result = response.result;
      if (!result?.configured) {
        setError(result?.message || 'Configure Server URL and API Token in Settings first.');
        return;
      }

      const okCount = result.outcomes.filter((o) => o.status === 'synced' || o.status === 'unchanged').length;
      const errCount = result.outcomes.filter((o) => o.status === 'error').length;
      if (result.outcomes.length === 0) {
        setSyncMessage('No enabled websites to sync.');
      } else if (errCount > 0) {
        setError(`Synced ${okCount} site(s), ${errCount} failed. Check site status for details.`);
      } else {
        setSyncMessage(`Synced ${okCount} site(s) successfully.`);
      }
    } catch {
      setError('Failed to trigger sync.');
    } finally {
      setSyncing(false);
    }
  }

  async function executeAddSite(targetOrigin: string) {
    setAdding(true);
    const permissionPattern = siteOriginPermissionPattern(targetOrigin);
    const pendingSite = createSite(targetOrigin);
    try {
      // Request immediately from the click handler so Chrome can show its permission prompt.
      const permissionRequest = chrome.permissions.request({ origins: [permissionPattern] });
      const pendingWrite = savePendingSite(pendingSite);
      const granted = await permissionRequest;
      await pendingWrite;
      const updated = await finishPendingSite(pendingSite, granted);
      setSites(updated);
      if (granted) {
        setRememberedPatterns((prev) => (prev.includes(permissionPattern) ? prev : [...prev, permissionPattern]));
      }
      if (!granted) {
        setError('Permission was not granted, so the website was not added.');
      } else if (configured) {
        await triggerSyncNow(pendingSite.origin);
      } else {
        setSyncMessage('Website authorized. Configure Server URL & Token in Settings to sync.');
      }
    } catch (cause) {
      await finishPendingSite(pendingSite, false).catch(() => undefined);
      await chrome.permissions.remove({ origins: [permissionPattern] }).catch(() => false);
      setError(cause instanceof Error ? cause.message : 'Could not add that website.');
    } finally {
      setAdding(false);
    }
  }

  function addCurrentSite() {
    setError('');
    setSyncMessage('');
    if (!currentSite) {
      setError('Open an HTTP or HTTPS website, then try again.');
      return;
    }
    if (sites.some((site) => site.origin === currentSite)) {
      setError('That website is already on your list.');
      return;
    }

    if (shouldShowRegrantWarning(currentSite, rememberedPatterns, currentSitePreAuthorized)) {
      setRegrantConfirmOrigin(currentSite);
      return;
    }

    void executeAddSite(currentSite);
  }

  function handleCancelRegrant() {
    setRegrantConfirmOrigin(null);
    setError('Permission was not granted, so the website was not added.');
  }

  function handleConfirmRegrant() {
    if (!regrantConfirmOrigin) return;
    const origin = regrantConfirmOrigin;
    setRegrantConfirmOrigin(null);
    void executeAddSite(origin);
  }

  async function removeSite(origin: string) {
    try {
      const updated = await removeSiteAndPermission(origin);
      const pattern = siteOriginPermissionPattern(origin);
      setSites(updated);
      setRememberedPatterns((prev) => (prev.includes(pattern) ? prev : [...prev, pattern]));
      setError('');
    } catch {
      setError('Could not remove that website.');
    }
  }

  function openSettings() {
    void chrome.tabs.create({ url: chrome.runtime.getURL('src/pages/settings/index.html') });
  }

  const enabledCount = sites.filter((s) => s.enabled).length;

  return (
    <main className="popup-shell">
      <header className="brand-row">
        <img className="brand-mark" src="/icons/icon-48.png" alt="CookieSync logo" width="38" height="38" />
        <div>
          <p className="eyebrow">COOKIE SYNC</p>
          <h1>Website list</h1>
        </div>
        <button className="settings-icon-button" type="button" onClick={openSettings} title="Open Settings" aria-label="Open Settings">
          ⚙
        </button>
        <span className={`status-pill ${configured ? 'is-ready' : ''}`}>
          <span /> {configured ? 'Ready' : 'Setup'}
        </span>
      </header>

      <section className="intro-card" aria-label="Sync status">
        <div className="intro-icon" aria-hidden="true">↗</div>
        <div className="intro-content">
          <p className="intro-title">{configured ? 'Auto-sync active' : 'Server not configured'}</p>
          <p className="intro-copy">
            {configured
              ? `Syncs on cookie change and every ${syncInterval} min.`
              : 'Add your Server URL and API Token in Settings to start syncing.'}
          </p>
        </div>
        {configured ? (
          <button
            className="sync-now-button"
            type="button"
            onClick={() => void triggerSyncNow()}
            disabled={!loaded || syncing || enabledCount === 0}
          >
            {syncing ? 'Syncing…' : 'Sync now'}
          </button>
        ) : (
          <button className="sync-now-button" type="button" onClick={openSettings}>
            Settings
          </button>
        )}
      </section>

      <section className="add-form" aria-label="Add the current website">
        <button className="add-current-button" type="button" onClick={() => addCurrentSite()} disabled={!loaded || !currentSite || adding}>
          {adding ? 'Requesting permission…' : 'Add current site'}
        </button>
        <p className="field-help" id="site-help">
          {currentSite ? `Current site: ${new URL(currentSite).hostname}. Chrome will ask before granting site access.` : 'Open an HTTP or HTTPS website to add it.'}
        </p>
        {error && <p className="form-error" id="form-error" role="alert">{error}</p>}
        {syncMessage && <p className="form-success" role="status">{syncMessage}</p>}
      </section>

      <section className="site-section" aria-labelledby="sites-heading">
        <div className="section-heading">
          <h2 id="sites-heading">Selected websites</h2>
          <span className="count-badge">{sites.length}</span>
          <button
            className="view-all-button"
            type="button"
            onClick={() => void chrome.tabs.create({ url: chrome.runtime.getURL('src/pages/sites/index.html') })}
          >
            View all <span aria-hidden="true">↗</span>
          </button>
        </div>
        {!loaded ? (
          <p className="empty-state">Loading your list…</p>
        ) : sites.length === 0 ? (
          <div className="empty-state">
            <span className="empty-icon" aria-hidden="true">◎</span>
            <p>No websites yet</p>
            <span>Add a site above to get started.</span>
          </div>
        ) : (
          <ul className="site-list">
            {sites.slice(0, 3).map((site) => (
              <li className="site-item" key={site.origin}>
                <span className="site-favicon" aria-hidden="true">{site.origin.replace(/^https?:\/\//, '').charAt(0).toUpperCase()}</span>
                <div className="site-info">
                  <span className="site-origin">{site.origin.replace(/^https?:\/\//, '')}</span>
                  <span className={`site-meta ${!site.enabled ? 'is-paused' : site.lastStatus === 'error' ? 'is-error' : ''}`}>
                    {formatSiteMeta(site)}
                  </span>
                </div>
                <button className="remove-button" type="button" onClick={() => void removeSite(site.origin)} aria-label={`Remove ${site.origin}`} title="Remove website">×</button>
              </li>
            ))}
          </ul>
        )}
        {loaded && sites.length > 3 && (
          <p className="latest-note">Showing the 3 most recently added websites.</p>
        )}
      </section>

      <footer className="privacy-note">
        <span aria-hidden="true">◇</span>
        <p>Cookies are only read and synced for sites you explicitly authorize. Cookie values are never logged.</p>
      </footer>

      {regrantConfirmOrigin && (
        <div className="confirm-overlay" role="alertdialog" aria-modal="true" aria-labelledby="regrant-title" aria-describedby="regrant-desc">
          <div className="confirm-dialog">
            <div className="confirm-badge">⚠ Permission warning</div>
            <h2 id="regrant-title">Re-authorize website access?</h2>
            <p id="regrant-desc" className="confirm-copy">
              CookieSync will read and sync all cookies (including subdomains) for{' '}
              <code>{siteOriginPermissionPattern(regrantConfirmOrigin)}</code>.
            </p>
            <p className="confirm-note">
              Chrome remembers your previous permission for this domain and will skip its native dialog, so please confirm here before re-enabling access.
            </p>
            <div className="confirm-actions">
              <button type="button" className="confirm-cancel-button" onClick={handleCancelRegrant}>
                Cancel
              </button>
              <button type="button" className="confirm-allow-button" onClick={handleConfirmRegrant}>
                Allow access
              </button>
            </div>
          </div>
        </div>
      )}
    </main>
  );
}

createRoot(document.getElementById('root')!).render(<Popup />);
