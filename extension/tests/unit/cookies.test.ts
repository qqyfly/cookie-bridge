import { beforeEach, describe, expect, it, vi } from 'vitest';
import { readAllCookiesForSites, readSiteCookies, readSiteListCookies, readWebsiteListCookies } from '../../src/cookies/cookies';
import type { Site } from '../../src/sites/site';

describe('cookie reader module', () => {
  const fakeCookies: chrome.cookies.Cookie[] = [
    {
      name: 'session_token',
      value: 'xyz123-secret-cookie-value',
      domain: 'example.com',
      hostOnly: true,
      path: '/',
      secure: true,
      httpOnly: true,
      sameSite: 'lax',
      session: true,
      storeId: '0',
    },
    {
      name: 'preferences',
      value: 'theme_dark',
      domain: 'example.com',
      hostOnly: false,
      path: '/',
      secure: false,
      httpOnly: false,
      sameSite: 'no_restriction',
      session: false,
      storeId: '0',
    },
  ];

  let getAllMock: ReturnType<typeof vi.fn>;
  let consoleLogSpy: ReturnType<typeof vi.spyOn>;
  let consoleErrorSpy: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    vi.restoreAllMocks();
    getAllMock = vi.fn().mockResolvedValue(fakeCookies);

    const storageData: Record<string, unknown> = {
      'cookiesync.sites': [
        { origin: 'https://site-a.example', addedAt: 100, enabled: true },
        { origin: 'https://site-b.example', addedAt: 200, enabled: true },
      ],
    };

    vi.stubGlobal('chrome', {
      cookies: {
        getAll: getAllMock,
      },
      storage: {
        local: {
          get: vi.fn().mockImplementation((key: string) =>
            Promise.resolve({ [key]: storageData[key] }),
          ),
          set: vi.fn().mockResolvedValue(undefined),
        },
      },
    });

    consoleLogSpy = vi.spyOn(console, 'log').mockImplementation(() => {});
    consoleErrorSpy = vi.spyOn(console, 'error').mockImplementation(() => {});
  });

  it('readSiteCookies queries candidate domains + partitionKey and deduplicates without logging raw values', async () => {
    const apiPathCookie: chrome.cookies.Cookie = {
      name: 'api_tok',
      value: 'secret-api-path',
      domain: 'api.example.com',
      hostOnly: true,
      path: '/api',
      secure: true,
      httpOnly: true,
      sameSite: 'lax',
      session: true,
      storeId: '0',
    };
    const partitionedCookie: chrome.cookies.Cookie = {
      name: 'cf_clearance',
      value: 'secret-cf-partition',
      domain: '.example.com',
      hostOnly: false,
      path: '/',
      secure: true,
      httpOnly: true,
      sameSite: 'no_restriction',
      session: false,
      storeId: '0',
      partitionKey: { topLevelSite: 'https://example.com' },
    };

    getAllMock.mockImplementation(async (details: chrome.cookies.GetAllDetails) => {
      if (details.domain === 'app.example.com') {
        return [fakeCookies[0]];
      }
      if (details.domain === 'example.com') {
        return [fakeCookies[0], fakeCookies[1], apiPathCookie, partitionedCookie];
      }
      if (details.url === 'https://app.example.com') {
        return [fakeCookies[0], fakeCookies[1]];
      }
      return [];
    });

    const cookies = await readSiteCookies('https://app.example.com');

    expect(getAllMock).toHaveBeenCalledWith({ domain: 'app.example.com', partitionKey: {} });
    expect(getAllMock).toHaveBeenCalledWith({ domain: 'example.com', partitionKey: {} });
    expect(getAllMock).toHaveBeenCalledWith({ url: 'https://app.example.com', partitionKey: {} });
    expect(cookies).toEqual([fakeCookies[0], fakeCookies[1], apiPathCookie, partitionedCookie]);
    expect(consoleLogSpy).toHaveBeenCalledWith(
      '[CookieSync] Read 4 cookie(s) for https://app.example.com',
    );
    const loggedText = JSON.stringify(consoleLogSpy.mock.calls);
    expect(loggedText).not.toContain('xyz123-secret-cookie-value');
    expect(loggedText).not.toContain('secret-api-path');
    expect(loggedText).not.toContain('secret-cf-partition');
  });

  it('retries without partitionKey when browser rejects unexpected partitionKey property', async () => {
    getAllMock.mockImplementation(async (details: chrome.cookies.GetAllDetails) => {
      if ('partitionKey' in details) {
        throw new Error("TypeError: Error in invocation of cookies.getAll: Unexpected property: 'partitionKey'.");
      }
      return fakeCookies;
    });

    const cookies = await readSiteCookies('https://legacy-chrome.example');

    expect(getAllMock).toHaveBeenCalledWith({ domain: 'legacy-chrome.example', partitionKey: {} });
    expect(getAllMock).toHaveBeenCalledWith({ domain: 'legacy-chrome.example' });
    expect(getAllMock).toHaveBeenCalledWith({ url: 'https://legacy-chrome.example' });
    expect(cookies).toEqual(fakeCookies);
  });

  it('readSiteCookies catches non-partitionKey errors and logs them to console', async () => {
    const error = new Error('Permission denied');
    getAllMock.mockRejectedValueOnce(error);

    const cookies = await readSiteCookies('https://denied.example');

    expect(cookies).toEqual([]);
    expect(consoleErrorSpy).toHaveBeenCalledWith(
      expect.stringContaining('Error reading cookies for https://denied.example'),
      error,
    );
  });

  it('handles chrome.cookies being undefined gracefully', async () => {
    vi.stubGlobal('chrome', {
      storage: {
        local: {
          get: vi.fn().mockResolvedValue({}),
        },
      },
    });

    const singleResult = await readSiteCookies('https://site-a.example');
    expect(singleResult).toEqual([]);
    expect(consoleErrorSpy).toHaveBeenCalledWith(
      expect.stringContaining('chrome.cookies API is unavailable'),
    );

    const listResult = await readSiteListCookies();
    expect(listResult).toEqual([]);
  });

  it('readSiteListCookies reads cookies for all given sites without logging values', async () => {
    const sites: Site[] = [
      { origin: 'https://alpha.example', addedAt: 1, enabled: true },
      { origin: 'https://beta.example', addedAt: 2, enabled: true },
    ];

    const results = await readSiteListCookies(sites);

    expect(getAllMock).toHaveBeenCalledWith({ domain: 'alpha.example', partitionKey: {} });
    expect(getAllMock).toHaveBeenCalledWith({ url: 'https://alpha.example', partitionKey: {} });
    expect(getAllMock).toHaveBeenCalledWith({ domain: 'beta.example', partitionKey: {} });
    expect(getAllMock).toHaveBeenCalledWith({ url: 'https://beta.example', partitionKey: {} });
    expect(results).toEqual([
      { origin: 'https://alpha.example', cookies: fakeCookies },
      { origin: 'https://beta.example', cookies: fakeCookies },
    ]);
    expect(consoleLogSpy).toHaveBeenCalledWith(
      expect.stringContaining('Reading cookies for website list (2 site(s))'),
    );
    expect(JSON.stringify(consoleLogSpy.mock.calls)).not.toContain('xyz123-secret-cookie-value');
  });

  it('readSiteListCookies works with an array of string origins', async () => {
    const origins = ['https://foo.example', 'https://bar.example'];
    const results = await readSiteListCookies(origins);

    expect(getAllMock).toHaveBeenCalledWith({ domain: 'foo.example', partitionKey: {} });
    expect(getAllMock).toHaveBeenCalledWith({ domain: 'bar.example', partitionKey: {} });
    expect(results).toHaveLength(2);
  });

  it('readSiteListCookies loads stored sites when no argument is passed', async () => {
    const results = await readSiteListCookies();

    expect(getAllMock).toHaveBeenCalledWith({ domain: 'site-b.example', partitionKey: {} });
    expect(getAllMock).toHaveBeenCalledWith({ domain: 'site-a.example', partitionKey: {} });
    expect(results).toHaveLength(2);
  });

  it('provides aliases readAllCookiesForSites and readWebsiteListCookies', () => {
    expect(readAllCookiesForSites).toBe(readSiteListCookies);
    expect(readWebsiteListCookies).toBe(readSiteListCookies);
  });
});
