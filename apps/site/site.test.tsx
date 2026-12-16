import { expect, test } from 'bun:test';
import { renderToStaticMarkup } from 'react-dom/server';
import { App } from './src/App';

test('visitors can find availability and try the demo before release', () => {
  const html = renderToStaticMarkup(<App />);
  expect(html.match(/aria-label="TailConnect home"/g)).toHaveLength(2);
  expect(html.match(/href="\/docs"/g)).toHaveLength(2);
  expect(html).toContain('How TailConnect compares');
  expect(html).toContain('href="#get"');
  expect(html).toContain('id="get"');
  expect(html).toContain('Public downloads aren’t available yet');
  expect(html).not.toContain('Get TailConnect');
  expect(html.match(/Try interactive demo/g)).toHaveLength(2);
});

test('both release links use the configured destination and the demo stays available', () => {
  const url = 'https://example.com/early-access';
  const html = renderToStaticMarkup(<App releaseUrl={url} />);
  expect(html).toContain('Get TailConnect');
  expect(html.split(`href="${url}"`)).toHaveLength(3);
  expect(html).not.toContain('private preview');
  expect(html).toContain('Try interactive demo');
});

test('a configured source link accompanies downloads and stays off the preview page', () => {
  const url = 'https://example.com/source/v1.0.0.tar.gz';
  const preview = renderToStaticMarkup(<App sourceUrl={url} />);
  expect(preview).not.toContain(url);
  const html = renderToStaticMarkup(<App downloadVersion="1.0.0" sourceUrl={url} />);
  expect(html).toContain(`href="${url}"`);
  expect(html).toContain('Source code');
  for (const invalid of ['http://example.com/files', 'https://user:pass@example.com/files']) {
    expect(() => renderToStaticMarkup(<App downloadVersion="1.0.0" sourceUrl={invalid} />)).toThrow(
      'VITE_TAILASSIST_SOURCE_URL',
    );
  }
});

test('the pre-rendered page includes every in-page navigation target', () => {
  const html = renderToStaticMarkup(<App />);
  for (const [, id] of html.matchAll(/href="#([^"]+)"/g)) {
    expect(html).toContain(`id="${id}"`);
  }
});

test('every desktop build has an architecture-specific installer and portable alternative', () => {
  const html = renderToStaticMarkup(
    <App downloadVersion="0.2.17" releaseUrl="https://example.com/signup" />,
  );
  expect(html).toContain('href="#get"');
  expect(html).toContain('Try interactive demo');
  expect(html).not.toContain('private preview');
  expect(html).toContain('href="/downloads/SHA256SUMS.txt"');
  expect(html).not.toContain('.asc"');
  expect(html.match(/aria-label="Download TailConnect for /g)).toHaveLength(5);
  const packages = Array.from(
    html.matchAll(/href="\/downloads\/tailconnect_0\.2\.17_([^"]+)"/g),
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

test('signed releases offer a public key and matching checksum signature', () => {
  const page = renderToStaticMarkup(<App downloadVersion="0.2.20" signedChecksums />);
  expect(page).toContain('href="/downloads/SHA256SUMS.txt.asc"');
  expect(page).toContain('href="/downloads/tailconnect-release.asc"');
  expect(renderToStaticMarkup(<App signedChecksums />)).not.toContain('/downloads/');
});
