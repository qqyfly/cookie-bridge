import { describe, expect, it } from 'vitest';
import {
  allPermissionPatternsForSite,
  exactOriginPermissionPattern,
  getCandidateCookieDomains,
  getRegistrableDomain,
  normalizeSiteUrl,
  siteOriginPermissionPattern,
} from '../../src/sites/site';

describe('site helpers', () => {
  it('normalizes a hostname to an HTTPS origin', () => {
    expect(normalizeSiteUrl('example.com/path')).toBe('https://example.com');
  });

  it('preserves an explicit HTTP origin and port', () => {
    expect(normalizeSiteUrl('http://localhost:3000')).toBe('http://localhost:3000');
  });

  it('rejects unsupported protocols', () => {
    expect(() => normalizeSiteUrl('javascript:alert(1)')).toThrow('Only HTTP and HTTPS');
  });

  it('rejects credentials embedded in the URL', () => {
    expect(() => normalizeSiteUrl('https://user:secret@example.com')).toThrow('must not contain');
  });

  it('rejects an empty address', () => {
    expect(() => normalizeSiteUrl('  ')).toThrow('Enter a website address');
  });

  it('extracts registrable domains and candidate cookie domains', () => {
    expect(getRegistrableDomain('https://www.example.com')).toBe('example.com');
    expect(getRegistrableDomain('https://a.b.example.com')).toBe('example.com');
    expect(getRegistrableDomain('https://shop.example.co.uk')).toBe('example.co.uk');
    expect(getRegistrableDomain('http://localhost:3000')).toBe('localhost');
    expect(getRegistrableDomain('http://127.0.0.1:8080')).toBe('127.0.0.1');

    expect(getCandidateCookieDomains('https://a.b.example.com')).toEqual([
      'a.b.example.com',
      'b.example.com',
      'example.com',
    ]);
    expect(getCandidateCookieDomains('https://shop.example.co.uk')).toEqual([
      'shop.example.co.uk',
      'example.co.uk',
    ]);
    expect(getCandidateCookieDomains('http://localhost:3000')).toEqual(['localhost']);
  });

  it('builds wildcard site-and-subdomain permission patterns', () => {
    expect(siteOriginPermissionPattern('https://www.example.com')).toBe('*://*.example.com/*');
    expect(siteOriginPermissionPattern('https://example.com')).toBe('*://*.example.com/*');
    expect(siteOriginPermissionPattern('https://shop.example.co.uk')).toBe('*://*.example.co.uk/*');
    expect(siteOriginPermissionPattern('http://localhost:3000')).toBe('*://localhost/*');
    expect(exactOriginPermissionPattern('https://www.example.com')).toBe('https://www.example.com/*');
    expect(allPermissionPatternsForSite('https://www.example.com')).toEqual([
      '*://*.example.com/*',
      'https://www.example.com/*',
    ]);
  });
});
