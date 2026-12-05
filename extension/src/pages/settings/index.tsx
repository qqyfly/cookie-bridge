import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { createRoot } from 'react-dom/client';
import {
  DEFAULT_SYNC_INTERVAL_MINUTES,
  loadSyncSettings,
  saveSyncSettings,
  serverOriginPermissionPattern,
} from '../../settings/sync-settings';
import { verifyConnection, type VerifyAuthResponse } from '../../sync/client';
import './settings.css';

function SettingsPage() {
  const [serverUrl, setServerUrl] = useState('');
  const [apiToken, setApiToken] = useState('');
  const [showToken, setShowToken] = useState(false);
  const [clientId, setClientId] = useState('');
  const [clientName, setClientName] = useState('');
  const [syncIntervalMinutes, setSyncIntervalMinutes] = useState(String(DEFAULT_SYNC_INTERVAL_MINUTES));
  const [loaded, setLoaded] = useState(false);
  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [message, setMessage] = useState('');
  const [error, setError] = useState('');
  const [verifyInfo, setVerifyInfo] = useState<VerifyAuthResponse | null>(null);

  useEffect(() => {
    void loadSyncSettings()
      .then((settings) => {
        setServerUrl(settings.serverUrl);
        setApiToken(settings.apiToken);
        setClientId(settings.clientId);
        setClientName(settings.clientName);
        setSyncIntervalMinutes(String(settings.syncIntervalMinutes));
      })
      .catch(() => setError('Could not load saved settings.'))
      .finally(() => setLoaded(true));
  }, []);

  async function ensureServerPermission(url: string): Promise<boolean> {
    if (!url.trim()) return true;
    const pattern = serverOriginPermissionPattern(url);
    if (!chrome?.permissions?.request) return true;
    const granted = await chrome.permissions.request({ origins: [pattern] });
    return granted;
  }

  async function handleSave(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setError('');
    setMessage('');
    setVerifyInfo(null);
    setSaving(true);

    try {
      let permissionWarning = '';
      if (serverUrl.trim()) {
        const granted = await ensureServerPermission(serverUrl);
        if (!granted) {
          permissionWarning = ' (Server host permission was declined; remote sync cannot connect until granted.)';
        }
      }

      const saved = await saveSyncSettings({
        serverUrl,
        apiToken,
        clientName,
        syncIntervalMinutes,
      });

      setServerUrl(saved.serverUrl);
      setApiToken(saved.apiToken);
      setClientId(saved.clientId);
      setClientName(saved.clientName);
      setSyncIntervalMinutes(String(saved.syncIntervalMinutes));

      await chrome.runtime.sendMessage({
        type: 'RECONFIGURE_ALARM',
        syncIntervalMinutes: saved.syncIntervalMinutes,
      }).catch(() => undefined);

      setMessage(`Settings saved on this device.${permissionWarning}`);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'Could not save settings.');
    } finally {
      setSaving(false);
    }
  }

  async function handleTestConnection() {
    setError('');
    setMessage('');
    setVerifyInfo(null);
    setTesting(true);

    try {
      const granted = await ensureServerPermission(serverUrl);
      if (!granted) {
        throw new Error('Host permission for the server URL was not granted.');
      }
      const res = await verifyConnection(serverUrl, apiToken);
      setVerifyInfo(res);
      setMessage(`Connected as user "${res.user_id}" (${res.token_name}).`);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'Connection verification failed.');
    } finally {
      setTesting(false);
    }
  }

  const configured = Boolean(serverUrl.trim() && apiToken.trim());

  return (
    <main className="settings-page">
      <header className="settings-header">
        <a className="back-link" href={chrome.runtime.getURL('src/pages/sites/index.html')}>
          <span aria-hidden="true">←</span> Selected websites
        </a>
        <div className="settings-brand">
          <img src="/icons/icon-48.png" alt="" width="40" height="40" />
          <div>
            <p className="settings-eyebrow">COOKIE SYNC</p>
            <h1>Settings</h1>
          </div>
        </div>
        <p className="settings-subtitle">Configure your self-hosted Cookie Bridge server, Bearer token, and client identity.</p>
      </header>

      <section className="settings-card" aria-labelledby="server-title">
        <div className="settings-card-heading">
          <span className="settings-symbol" aria-hidden="true">↗</span>
          <div>
            <h2 id="server-title">Remote sync &amp; authentication</h2>
            <p>Stored locally in this Chrome profile. Chrome will request host access for the server origin.</p>
          </div>
          <span className={`local-pill ${configured ? 'is-ready' : ''}`}>
            <span /> {configured ? 'Configured' : 'Incomplete'}
          </span>
        </div>

        <form onSubmit={(event) => void handleSave(event)}>
          <div className="field-group">
            <label htmlFor="server-url">Server URL</label>
            <input
              id="server-url"
              type="url"
              inputMode="url"
              autoComplete="url"
              placeholder="https://api.example.com"
              value={serverUrl}
              onChange={(event) => {
                setServerUrl(event.target.value);
                setMessage('');
                setError('');
              }}
              disabled={!loaded || saving || testing}
              aria-describedby="server-help"
            />
            <p id="server-help" className="server-help">
              Base URL of your Go server (e.g. https://cookies.example.com or http://127.0.0.1:8080). Do not include credentials.
            </p>
          </div>

          <div className="field-group">
            <label htmlFor="api-token">API Token</label>
            <div className="token-input-row">
              <input
                id="api-token"
                type={showToken ? 'text' : 'password'}
                autoComplete="off"
                spellCheck={false}
                placeholder="cb_live_..."
                value={apiToken}
                onChange={(event) => {
                  setApiToken(event.target.value);
                  setMessage('');
                  setError('');
                }}
                disabled={!loaded || saving || testing}
                aria-describedby="token-help"
              />
              <button
                type="button"
                className="secondary-button"
                onClick={() => setShowToken((prev) => !prev)}
                disabled={!loaded}
              >
                {showToken ? 'Hide' : 'Show'}
              </button>
            </div>
            <p id="token-help" className="server-help">
              Generated on your VPS via <code>cookie-bridge-server token create --scopes cookies:write</code>.
            </p>
          </div>

          <div className="field-row">
            <div className="field-group">
              <label htmlFor="client-name">Client Name</label>
              <input
                id="client-name"
                type="text"
                placeholder="MacBook-Chrome"
                maxLength={128}
                value={clientName}
                onChange={(event) => {
                  setClientName(event.target.value);
                  setMessage('');
                  setError('');
                }}
                disabled={!loaded || saving || testing}
              />
              <p className="server-help">Friendly name to distinguish this browser across devices.</p>
            </div>

            <div className="field-group">
              <label htmlFor="sync-interval">Auto-sync Interval (minutes)</label>
              <input
                id="sync-interval"
                type="number"
                min={1}
                max={1440}
                step={1}
                value={syncIntervalMinutes}
                onChange={(event) => {
                  setSyncIntervalMinutes(event.target.value);
                  setMessage('');
                  setError('');
                }}
                disabled={!loaded || saving || testing}
              />
              <p className="server-help">Periodic fallback sync interval (1–1440 min).</p>
            </div>
          </div>

          <div className="field-group">
            <label htmlFor="client-id">Client ID (auto-generated UUID)</label>
            <input
              id="client-id"
              type="text"
              value={clientId}
              readOnly
              className="readonly-input"
            />
          </div>

          <div className="settings-actions">
            <button type="submit" className="primary-button" disabled={!loaded || saving || testing}>
              {saving ? 'Saving…' : 'Save settings'}
            </button>
            <button
              type="button"
              className="secondary-button"
              onClick={() => void handleTestConnection()}
              disabled={!loaded || saving || testing || !serverUrl.trim() || !apiToken.trim()}
            >
              {testing ? 'Testing…' : 'Test connection'}
            </button>
          </div>

          {error && <p className="settings-error" role="alert">{error}</p>}
          {message && <p className="settings-success" role="status">{message}</p>}

          {verifyInfo && (
            <dl className="verify-box" aria-label="Verified token details">
              <div>
                <dt>User</dt>
                <dd>{verifyInfo.user_id}</dd>
              </div>
              <div>
                <dt>Token Name</dt>
                <dd>{verifyInfo.token_name}</dd>
              </div>
              <div>
                <dt>Scopes</dt>
                <dd>{verifyInfo.scopes.join(', ')}</dd>
              </div>
              <div>
                <dt>Allowed Sites</dt>
                <dd>{verifyInfo.allowed_sites?.length ? verifyInfo.allowed_sites.join(', ') : '* (all authorized sites)'}</dd>
              </div>
            </dl>
          )}
        </form>

        <div className="settings-notice">
          <span aria-hidden="true">ⓘ</span>
          <p>Cookies are only read and transmitted for websites you explicitly authorize. Cookie values are never logged.</p>
        </div>
      </section>
    </main>
  );
}

createRoot(document.getElementById('root')!).render(<SettingsPage />);
