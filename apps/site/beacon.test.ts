import { expect, test } from 'bun:test';
import {
  downloadPayload,
  normalizePath,
  pageviewPayload,
  referrerHost,
  trackingAllowed,
} from './src/beacon';
import { platforms } from './src/downloads';

test('paths are lower-cased, stripped of query and hash, and lose trailing slashes', () => {
  expect(normalizePath('/')).toBe('/');
  expect(normalizePath('')).toBe('/');
  expect(normalizePath('/Stats/')).toBe('/stats');
  expect(normalizePath('/stats?utm_source=x#top')).toBe('/stats');
  expect(normalizePath('/stats.html')).toBe('/stats');
  expect(normalizePath('/index.html')).toBe('/');
  expect(normalizePath('/docs/reference/privacy/')).toBe('/docs/reference/privacy');
});

test('paths the collector would reject are not sent', () => {
  expect(normalizePath('/a.b')).toBeNull();
  expect(normalizePath('/docs/ü')).toBeNull();
  expect(normalizePath(`/${'a'.repeat(64)}`)).toBeNull();
  expect(normalizePath(`/${'a'.repeat(63)}`)).toBe(`/${'a'.repeat(63)}`);
});

test('only external http referrers keep a hostname', () => {
  expect(referrerHost('https://news.ycombinator.com/item?id=1', 'tailconnect.com')).toBe(
    'news.ycombinator.com',
  );
  expect(referrerHost('https://Example.COM:8443/x', 'tailconnect.com')).toBe('example.com');
  expect(referrerHost('', 'tailconnect.com')).toBeUndefined();
  expect(referrerHost('not a url', 'tailconnect.com')).toBeUndefined();
  expect(referrerHost('android-app://com.google.android.gm', 'tailconnect.com')).toBeUndefined();
  expect(referrerHost('https://tailconnect.com/docs', 'tailconnect.com')).toBeUndefined();
  expect(referrerHost('https://www.tailconnect.com/', 'tailconnect.com')).toBeUndefined();
  expect(referrerHost('https://tailconnect.com/', 'www.tailconnect.com')).toBeUndefined();
  expect(referrerHost('https://[::1]/', 'tailconnect.com')).toBeUndefined();
});

test('page views carry a path and, when external, a referrer host', () => {
  expect(pageviewPayload('/stats/', 'https://news.ycombinator.com/', 'tailconnect.com')).toEqual({
    type: 'pageview',
    path: '/stats',
    ref: 'news.ycombinator.com',
  });
  const own = pageviewPayload('/', 'https://tailconnect.com/stats', 'tailconnect.com');
  expect(own).toEqual({ type: 'pageview', path: '/' });
  expect(own).not.toHaveProperty('ref');
  expect(pageviewPayload('/a.b', '', 'tailconnect.com')).toBeNull();
  expect(JSON.stringify(own).length).toBeLessThanOrEqual(512);
});

test('every listed download suffix builds a valid payload', () => {
  const suffixes = platforms.flatMap(({ installers, others }) => [
    ...installers.map(({ suffix }) => suffix),
    ...others.map(([suffix]) => suffix),
  ]);
  expect(suffixes.length).toBeGreaterThan(10);
  for (const suffix of suffixes) {
    expect(downloadPayload(suffix, 'list')).toEqual({
      type: 'download',
      asset: suffix,
      source: 'list',
    });
  }
  expect(downloadPayload('darwin_arm64.dmg', 'quick')).toEqual({
    type: 'download',
    asset: 'darwin_arm64.dmg',
    source: 'quick',
  });
});

test('anything that is not a release installer is not reported', () => {
  for (const suffix of [
    'SHA256SUMS.txt',
    'tailconnect_v1.0.0_darwin_arm64.dmg',
    'linux_riscv_amd64.deb',
    'darwin_arm64.dmg.sig',
    '../darwin_arm64.dmg',
    '',
  ]) {
    expect(downloadPayload(suffix, 'list')).toBeNull();
  }
});

test('Do Not Track and Global Privacy Control switch the beacon off', () => {
  expect(trackingAllowed({})).toBe(true);
  expect(trackingAllowed({ doNotTrack: '0', globalPrivacyControl: false })).toBe(true);
  expect(trackingAllowed({ doNotTrack: null })).toBe(true);
  expect(trackingAllowed({ doNotTrack: '1' })).toBe(false);
  expect(trackingAllowed({ globalPrivacyControl: true })).toBe(false);
});
