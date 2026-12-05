import { readSiteCookies, readSiteListCookies } from '../cookies/cookies';
import { getOrCreateClientId, SYNC_INTERVAL_STORAGE_KEY } from '../settings/sync-settings';
import {
  configurePeriodicAlarm,
  DEBOUNCE_ALARM_NAME,
  flushDirtySites,
  handleCookieChanged,
  PERIODIC_ALARM_NAME,
  syncEnabledSites,
} from '../sync/scheduler';

const SETTINGS_MENU_ID = 'cookiesync-open-settings';

// Expose safe helpers on service worker global scope for DevTools console testing
Object.assign(globalThis, {
  readSiteCookies,
  readSiteListCookies,
  syncEnabledSites,
});

function ensureBackgroundInitialized(): void {
  void getOrCreateClientId();
  void configurePeriodicAlarm();
}

chrome.runtime.onInstalled.addListener(() => {
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({
      id: SETTINGS_MENU_ID,
      title: 'Settings',
      contexts: ['action'],
    });
  });
  ensureBackgroundInitialized();
});

chrome.runtime.onStartup.addListener(() => {
  ensureBackgroundInitialized();
});

chrome.contextMenus.onClicked.addListener((info) => {
  if (info.menuItemId === SETTINGS_MENU_ID) {
    void chrome.tabs.create({
      url: chrome.runtime.getURL('src/pages/settings/index.html'),
    });
  }
});

chrome.cookies.onChanged.addListener((changeInfo) => {
  void handleCookieChanged(changeInfo);
});

chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name === DEBOUNCE_ALARM_NAME) {
    void flushDirtySites();
  } else if (alarm.name === PERIODIC_ALARM_NAME) {
    void syncEnabledSites();
  }
});

chrome.storage.onChanged.addListener((changes, areaName) => {
  if (areaName === 'local' && changes[SYNC_INTERVAL_STORAGE_KEY]) {
    const nextVal = changes[SYNC_INTERVAL_STORAGE_KEY].newValue;
    if (typeof nextVal === 'number') {
      void configurePeriodicAlarm(nextVal);
    }
  }
});

chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
  if (message?.type === 'READ_SITE_LIST_COOKIES') {
    void readSiteListCookies().then((results) => {
      sendResponse({ success: true, results });
    });
    return true;
  }

  if (message?.type === 'SYNC_NOW') {
    const origin = typeof message.origin === 'string' ? message.origin : undefined;
    void syncEnabledSites(origin ? { origin } : undefined)
      .then((result) => {
        sendResponse({ success: true, result });
      })
      .catch((cause) => {
        sendResponse({
          success: false,
          error: cause instanceof Error ? cause.message : 'Sync failed',
        });
      });
    return true;
  }

  if (message?.type === 'RECONFIGURE_ALARM') {
    const minutes = typeof message.syncIntervalMinutes === 'number' ? message.syncIntervalMinutes : undefined;
    void configurePeriodicAlarm(minutes)
      .then(() => {
        sendResponse({ success: true });
      })
      .catch((cause) => {
        sendResponse({
          success: false,
          error: cause instanceof Error ? cause.message : 'Failed to configure alarm',
        });
      });
    return true;
  }

  return false;
});
