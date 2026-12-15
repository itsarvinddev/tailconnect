import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { inflateSync } from 'node:zlib';
import { renderPng, renderSvg } from './gen-desktop-icons.mjs';

const desktop = 'desktop/build/icons';
const asset = (path) => readFileSync(new URL(`../apps/${path}`, import.meta.url));

// The generator writes a single IDAT after IHDR. Compare uncompressed pixels
// so differences between Node's zlib versions don't fail the artwork check.
function pixels(png) {
  assert.equal(png.toString('ascii', 37, 41), 'IDAT');
  return inflateSync(png.subarray(41, 41 + png.readUInt32BE(33)));
}

function assertPng(png, size, options) {
  assert.equal(png.toString('hex', 0, 8), '89504e470d0a1a0a');
  assert.equal(png.toString('ascii', 12, 16), 'IHDR');
  assert.equal(png.readUInt32BE(16), size);
  assert.equal(png.readUInt32BE(20), size);
  assert.equal(png.toString('ascii', png.length - 8, png.length - 4), 'IEND');
  assert.ok(pixels(png).equals(pixels(renderPng(size, options))), `stale ${size}px artwork`);
}

test('Pointer T has the same app name on desktop, web and the public site', () => {
  const manifest = JSON.parse(asset('web/public/manifest.webmanifest').toString());
  assert.equal(manifest.short_name, 'TailConnect');
  assert.match(manifest.name, /^TailConnect\b/);
  assert.match(renderSvg(), /aria-label="TailConnect"/);
  for (const app of ['web', 'site']) {
    assert.match(asset(`${app}/index.html`).toString(), /<title>TailConnect\b/);
  }
  assert.match(asset('desktop/build/linux/tailassist.desktop').toString(), /^Name=TailConnect$/m);
  assert.match(
    asset('desktop/build/darwin/Info.plist').toString(),
    /<key>CFBundleDisplayName<\/key>\s*<string>TailConnect<\/string>/,
  );
  assert.match(
    asset('desktop/build/windows/tailassist.manifest').toString(),
    /<description>TailConnect\b/,
  );
});

test('desktop, web and site ship the canonical Pointer T vectors', () => {
  const icon = renderSvg();
  const favicon = renderSvg({ compact: true });
  assert.notEqual(favicon, icon);
  assert.equal(asset(`${desktop}/tailassist.svg`).toString(), icon);
  assert.equal(asset(`${desktop}/tailassist-mark.svg`).toString(), renderSvg({ logo: true }));
  for (const app of ['web', 'site']) {
    assert.equal(asset(`${app}/public/icon.svg`).toString(), icon);
    assert.equal(asset(`${app}/public/favicon.svg`).toString(), favicon);
  }
});

test('standalone PNGs match the current artwork, appearance and dimensions', () => {
  for (const size of [256, 512]) assertPng(asset(`${desktop}/tailassist-${size}.png`), size);
  assertPng(asset(`${desktop}/tailassist-mark-1024.png`), 1024, { logo: true });
  for (const appearance of ['standard', 'light', 'dark', 'tinted']) {
    assertPng(asset(`${desktop}/tailassist-${appearance}-1024.png`), 1024, {
      appearance,
      fullBleed: true,
    });
  }
  for (const size of [192, 512]) {
    assertPng(asset(`web/public/icon-${size}.png`), size, { fullBleed: true });
  }
  for (const app of ['web', 'site']) {
    assertPng(asset(`${app}/public/apple-touch-icon.png`), 180, { fullBleed: true });
  }
});

test('Windows ICO directory entries point to matching PNG frames', () => {
  const ico = asset(`${desktop}/tailassist.ico`);
  assert.equal(ico.readUInt16LE(2), 1);
  const sizes = [];
  for (let i = 0; i < ico.readUInt16LE(4); i++) {
    const entry = 6 + i * 16;
    const size = ico[entry] || 256;
    assert.equal(ico[entry + 1] || 256, size);
    const length = ico.readUInt32LE(entry + 8);
    const offset = ico.readUInt32LE(entry + 12);
    assert.ok(offset + length <= ico.length);
    assertPng(ico.subarray(offset, offset + length), size);
    sizes.push(size);
  }
  assert.deepEqual(
    sizes.sort((a, b) => a - b),
    [16, 32, 48, 64, 256],
  );
});

test('macOS ICNS contains every PNG representation at its declared size', () => {
  const icns = asset(`${desktop}/tailassist.icns`);
  assert.equal(icns.toString('ascii', 0, 4), 'icns');
  assert.equal(icns.readUInt32BE(4), icns.length);
  const sizes = { icp4: 16, icp5: 32, ic07: 128, ic08: 256, ic09: 512, ic10: 1024 };
  const types = [];
  for (let offset = 8; offset < icns.length; ) {
    const type = icns.toString('ascii', offset, offset + 4);
    const end = offset + icns.readUInt32BE(offset + 4);
    assert.ok(end > offset + 8 && end <= icns.length);
    assertPng(icns.subarray(offset + 8, end), sizes[type]);
    types.push(type);
    offset = end;
  }
  assert.deepEqual(types.sort(), Object.keys(sizes).sort());
});
