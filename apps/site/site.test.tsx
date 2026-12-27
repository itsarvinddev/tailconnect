import { expect, test } from 'bun:test';
import { renderToStaticMarkup } from 'react-dom/server';
import { App } from './src/App';
import {
  filename,
  platforms,
  recommend,
  refineVisitor,
  releaseAsset,
  releaseTag,
  visitorFromUserAgent,
} from './src/downloads';

const releases = 'https://github.com/itsarvinddev/tailconnect/releases';

test('without a pinned version, visitors are sent to GitHub Releases and can try the demo', () => {
  const html = renderToStaticMarkup(<App />);
  expect(html.match(/aria-label="TailConnect home"/g)).toHaveLength(2);
  expect(html.match(/href="\/docs"/g)).toHaveLength(2);
  expect(html).toContain('How TailConnect compares');
  expect(html).toContain('id="get"');
  expect(html).toContain('Get TailConnect');
  expect(html.split(`href="${releases}"`)).toHaveLength(3);
  expect(html).not.toContain('private preview');
  expect(html).not.toContain('aren’t available yet');
  expect(html.match(/Try interactive demo/g)).toHaveLength(2);
});

test('both release links use a configured destination and the demo stays available', () => {
  const url = 'https://example.com/early-access';
  const html = renderToStaticMarkup(<App releaseUrl={url} />);
  expect(html).toContain('Get TailConnect');
  expect(html.split(`href="${url}"`)).toHaveLength(3);
  expect(html).not.toContain('private preview');
  expect(html).toContain('Try interactive demo');
});

test('a release page links the matching source code, or a configured source link', () => {
  const html = renderToStaticMarkup(<App downloadVersion="v1.0.0" />);
  expect(html).toContain(
    'href="https://github.com/itsarvinddev/tailconnect/archive/refs/tags/v1.0.0.tar.gz"',
  );
  expect(html).toContain(`href="${releases}/tag/v1.0.0"`);
  const url = 'https://example.com/source/v1.0.0.tar.gz';
  expect(renderToStaticMarkup(<App sourceUrl={url} />)).not.toContain(url);
  const custom = renderToStaticMarkup(<App downloadVersion="1.0.0" sourceUrl={url} />);
  expect(custom).toContain(`href="${url}"`);
  expect(custom).toContain('Source code');
  for (const invalid of ['http://example.com/files', 'https://user:pass@example.com/files']) {
    expect(() => renderToStaticMarkup(<App downloadVersion="1.0.0" sourceUrl={invalid} />)).toThrow(
      'VITE_TAILCONNECT_SOURCE_URL',
    );
  }
});

test('the pre-rendered page includes every in-page navigation target', () => {
  for (const html of [
    renderToStaticMarkup(<App />),
    renderToStaticMarkup(<App downloadVersion="v0.2.21" />),
  ]) {
    for (const [, id] of html.matchAll(/href="#([^"]+)"/g)) {
      expect(html).toContain(`id="${id}"`);
    }
  }
});

test('every desktop build links its GitHub release installer and other formats', () => {
  const html = renderToStaticMarkup(<App downloadVersion="v0.2.21-beta.5" />);
  expect(html).toContain('href="#get"');
  expect(html).toContain('href="#all-downloads"');
  expect(html).toContain('Try interactive demo');
  expect(html).not.toContain('private preview');
  expect(html).not.toContain('/downloads/');
  expect(html).not.toContain('.asc"');
  expect(html).toContain(`href="${releases}/tag/v0.2.21-beta.5"`);
  expect(html).toContain('GitHub releases page');
  expect(html.match(/aria-label="Download TailConnect for /g)).toHaveLength(8);
  const prefix = `${releases}/download/v0.2.21-beta.5/tailconnect_v0.2.21-beta.5_`.replaceAll(
    '.',
    '\\.',
  );
  const packages = Array.from(
    html.matchAll(new RegExp(`href="${prefix}([^"]+)"`, 'g')),
    ([, name]) => name,
  );
  expect(packages.sort()).toEqual(
    ['amd64', 'arm64']
      .flatMap((arch) => [
        `darwin_${arch}.dmg`,
        `darwin_${arch}.zip`,
        `windows_${arch}-setup.exe`,
        `windows_${arch}.zip`,
        `linux_${arch}.deb`,
        `linux_${arch}.rpm`,
        `linux_${arch}.pkg.tar.zst`,
        `linux_${arch}.AppImage`,
        `linux_${arch}.tar.gz`,
      ])
      .sort(),
  );
});

const userAgents = {
  mac: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15',
  ipad: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1',
  windows:
    'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36',
  ubuntu: 'Mozilla/5.0 (X11; Ubuntu; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0',
  fedoraArm: 'Mozilla/5.0 (X11; Fedora; Linux aarch64; rv:140.0) Gecko/20100101 Firefox/140.0',
  android:
    'Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36',
};

test('the main download button picks the visitor system, processor and Linux package', () => {
  const pick = (ua: string, hints = {}, touch = 0) =>
    recommend(refineVisitor(visitorFromUserAgent(ua, touch), hints));
  expect(pick(userAgents.mac)?.suffix).toBe('darwin_arm64.dmg');
  expect(pick(userAgents.mac)?.alternatives[0]?.suffix).toBe('darwin_amd64.dmg');
  expect(pick(userAgents.mac, { renderer: 'Apple M3 Pro' })?.suffix).toBe('darwin_arm64.dmg');
  expect(pick(userAgents.mac, { renderer: 'Intel(R) Iris(TM) Plus Graphics' })?.suffix).toBe(
    'darwin_amd64.dmg',
  );
  expect(pick(userAgents.mac, { architecture: 'x86' })?.alternatives[0]?.suffix).toBe(
    'darwin_arm64.dmg',
  );
  expect(pick(userAgents.windows)?.suffix).toBe('windows_amd64-setup.exe');
  expect(pick(userAgents.windows, { architecture: 'arm' })?.suffix).toBe('windows_arm64-setup.exe');
  expect(pick(userAgents.ubuntu)?.suffix).toBe('linux_amd64.deb');
  expect(pick(userAgents.ubuntu)?.alternatives.map(({ suffix }) => suffix)).toEqual([
    'linux_amd64.rpm',
    'linux_amd64.pkg.tar.zst',
    'linux_amd64.AppImage',
  ]);
  expect(pick(userAgents.fedoraArm)?.suffix).toBe('linux_arm64.rpm');
  expect(pick(userAgents.android)).toBeNull();
  expect(pick(userAgents.ipad, {}, 5)).toBeNull();
  expect(pick(userAgents.windows, { platform: 'Android' })).toBeNull();
  expect(pick('curl/8.0')).toBeNull();
});

test('every recommended download is one of the listed release files', () => {
  const listed = new Set(
    platforms.flatMap(({ installers, others }) => [
      ...installers.map(({ suffix }) => suffix),
      ...others.map(([suffix]) => suffix),
    ]),
  );
  for (const ua of Object.values(userAgents))
    for (const architecture of [undefined, 'arm', 'x86']) {
      const pick = recommend(refineVisitor(visitorFromUserAgent(ua), { architecture }));
      for (const suffix of [pick?.suffix, ...(pick?.alternatives.map((a) => a.suffix) ?? [])])
        if (suffix) expect(listed.has(suffix)).toBe(true);
    }
});

test('signed releases offer the checksums, their signature and the public key', () => {
  const page = renderToStaticMarkup(<App downloadVersion="0.2.20" signedChecksums />);
  for (const name of ['SHA256SUMS.txt', 'SHA256SUMS.txt.asc', 'tailconnect-release.asc'])
    expect(page).toContain(`href="${releases}/download/v0.2.20/${name}"`);
  expect(renderToStaticMarkup(<App signedChecksums />)).not.toContain('SHA256SUMS');
});

test('release file names and links follow the tag, with or without a leading v', () => {
  expect(releaseTag('0.2.21')).toBe('v0.2.21');
  expect(releaseTag('v0.2.21-beta.5')).toBe('v0.2.21-beta.5');
  expect(filename('0.2.21', 'linux_amd64.deb')).toBe('tailconnect_v0.2.21_linux_amd64.deb');
  expect(releaseAsset('v0.2.21', 'SHA256SUMS.txt')).toBe(
    `${releases}/download/v0.2.21/SHA256SUMS.txt`,
  );
  for (const invalid of ['../v1.0.0', 'latest', 'v1.0'])
    expect(() => releaseTag(invalid)).toThrow();
});
