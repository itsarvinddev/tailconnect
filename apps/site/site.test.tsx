import { expect, test } from 'bun:test';
import { renderToStaticMarkup } from 'react-dom/server';
import { App } from './src/App';
import { filename, releaseAsset, releaseTag } from './src/downloads';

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
      'VITE_TAILASSIST_SOURCE_URL',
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

test('every desktop build links its GitHub release installer and portable alternative', () => {
  const html = renderToStaticMarkup(<App downloadVersion="v0.2.21-beta.5" />);
  expect(html).toContain('href="#get"');
  expect(html).toContain('Try interactive demo');
  expect(html).not.toContain('private preview');
  expect(html).not.toContain('/downloads/');
  expect(html).not.toContain('.asc"');
  expect(html).toContain(`href="${releases}/tag/v0.2.21-beta.5"`);
  expect(html.match(/aria-label="Download TailConnect for /g)).toHaveLength(5);
  const prefix = `${releases}/download/v0.2.21-beta.5/tailconnect_v0.2.21-beta.5_`.replaceAll(
    '.',
    '\\.',
  );
  const packages = Array.from(
    html.matchAll(new RegExp(`href="${prefix}([^"]+)"`, 'g')),
    ([, name]) => name,
  );
  expect(packages.sort()).toEqual(
    [
      'darwin_universal.dmg',
      'darwin_universal.app.tar.gz',
      ...['amd64', 'arm64'].flatMap((arch) => [
        `windows_${arch}-setup.exe`,
        `windows_${arch}.zip`,
        `linux_${arch}.deb`,
        `linux_${arch}.tar.gz`,
      ]),
    ].sort(),
  );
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
