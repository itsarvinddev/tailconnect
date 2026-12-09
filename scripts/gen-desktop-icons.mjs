#!/usr/bin/env node
/**
 * Generates deterministic desktop app icons for Linux (SVG + PNG), macOS (.icns),
 * and Windows (.ico) with zero external dependencies.
 *
 * Usage: node scripts/gen-desktop-icons.mjs [outDir]
 *        (defaults to apps/desktop/build/icons)
 */
import { mkdirSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { deflateSync } from 'node:zlib';

// Canonical 512-unit artwork. PWA generation imports this renderer; keep the
// paths and gradient coordinates in BrandLogo.tsx aligned with this geometry.
const FRAME_PATH =
  'M176 132H332A48 48 0 0 1 380 180V220A18 18 0 0 1 344 220V180A12 12 0 0 0 332 168H176A12 12 0 0 0 164 180V296A12 12 0 0 0 176 308H224A18 18 0 0 1 224 344H176A48 48 0 0 1 128 296V180A48 48 0 0 1 176 132Z';
const POINTER = [
  [244, 230],
  [370, 306],
  [320, 320],
  [350, 372],
  [320, 390],
  [288, 336],
  [260, 368],
];
const FACET = [
  [244, 230],
  [370, 306],
  [320, 320],
  [350, 372],
  [336, 380.4],
  [303, 314],
];
const polygonPath = (points) =>
  `${points.map(([x, y], i) => `${i ? 'L' : 'M'}${x} ${y}`).join('')}Z`;

export function renderSvg() {
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512" fill="none" role="img" aria-labelledby="title">
  <title id="title">TailAssist</title>
  <defs>
    <linearGradient id="tile" x1="72" y1="32" x2="432" y2="488" gradientUnits="userSpaceOnUse">
      <stop stop-color="#0F1B33"/><stop offset="1" stop-color="#070D1A"/>
    </linearGradient>
    <radialGradient id="light" cx="140" cy="100" r="420" gradientUnits="userSpaceOnUse">
      <stop stop-color="#223F68" stop-opacity=".34"/><stop offset="1" stop-color="#223F68" stop-opacity="0"/>
    </radialGradient>
    <linearGradient id="edge" x1="256" y1="20" x2="256" y2="492" gradientUnits="userSpaceOnUse">
      <stop stop-color="#BAE6FD" stop-opacity=".24"/><stop offset="1" stop-color="#BAE6FD" stop-opacity=".025"/>
    </linearGradient>
    <linearGradient id="signal" x1="132" y1="132" x2="370" y2="222" gradientUnits="userSpaceOnUse">
      <stop stop-color="#38BDF8"/><stop offset=".5" stop-color="#0EA5E9"/><stop offset="1" stop-color="#6366F1"/>
    </linearGradient>
    <linearGradient id="pointer" x1="244" y1="230" x2="350" y2="390" gradientUnits="userSpaceOnUse">
      <stop stop-color="#F0FDFF"/><stop offset=".55" stop-color="#BAE6FD"/><stop offset="1" stop-color="#818CF8"/>
    </linearGradient>
  </defs>
  <rect x="20" y="20" width="472" height="472" rx="112" fill="url(#tile)"/>
  <rect x="20" y="20" width="472" height="472" rx="112" fill="url(#light)"/>
  <rect x="21" y="21" width="470" height="470" rx="111" stroke="url(#edge)" stroke-width="2"/>
  <path d="${FRAME_PATH}" fill="url(#signal)"/>
  <circle cx="362" cy="220" r="6" fill="#E0F2FE" fill-opacity=".9"/>
  <circle cx="224" cy="326" r="6" fill="#E0F2FE" fill-opacity=".9"/>
  <path d="${polygonPath(POINTER)}" fill="url(#pointer)"/>
  <path d="${polygonPath(FACET)}" fill="#38BDF8" fill-opacity=".28"/>
</svg>
`;
}

const mix = (a, b, t) => a.map((channel, i) => channel + (b[i] - channel) * t);
const clamp = (value) => Math.max(0, Math.min(1, value));

function linearGradient(x1, y1, x2, y2, stops) {
  const dx = x2 - x1;
  const dy = y2 - y1;
  const lengthSquared = dx * dx + dy * dy;
  return (x, y) => {
    const t = clamp(((x - x1) * dx + (y - y1) * dy) / lengthSquared);
    for (let i = 1; i < stops.length; i += 1) {
      if (t <= stops[i][0]) {
        const [start, a] = stops[i - 1];
        const [end, b] = stops[i];
        return mix(a, b, (t - start) / (end - start));
      }
    }
    return stops.at(-1)[1];
  };
}

const tileColor = linearGradient(72, 32, 432, 488, [
  [0, [15, 27, 51]],
  [1, [7, 13, 26]],
]);
const signalColor = linearGradient(132, 132, 370, 222, [
  [0, [56, 189, 248]],
  [0.5, [14, 165, 233]],
  [1, [99, 102, 241]],
]);
const pointerColor = linearGradient(244, 230, 350, 390, [
  [0, [240, 253, 255]],
  [0.55, [186, 230, 253]],
  [1, [129, 140, 248]],
]);

const CRC_TABLE = (() => {
  const table = new Uint32Array(256);
  for (let n = 0; n < 256; n += 1) {
    let c = n;
    for (let k = 0; k < 8; k += 1) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    table[n] = c >>> 0;
  }
  return table;
})();

function crc32(buf) {
  let c = 0xffffffff;
  for (let i = 0; i < buf.length; i += 1) c = CRC_TABLE[(c ^ buf[i]) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

function pngChunk(type, data) {
  const length = Buffer.alloc(4);
  length.writeUInt32BE(data.length, 0);
  const body = Buffer.concat([Buffer.from(type, 'ascii'), data]);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(body), 0);
  return Buffer.concat([length, body, crc]);
}

function encodePng(width, height, rgba) {
  const stride = width * 4;
  const raw = Buffer.alloc((stride + 1) * height);
  for (let y = 0; y < height; y += 1) {
    raw[y * (stride + 1)] = 0;
    rgba.copy(raw, y * (stride + 1) + 1, y * stride, (y + 1) * stride);
  }
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8;
  ihdr[9] = 6;
  return Buffer.concat([
    Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
    pngChunk('IHDR', ihdr),
    pngChunk('IDAT', deflateSync(raw, { level: 9 })),
    pngChunk('IEND', Buffer.alloc(0)),
  ]);
}

function insidePolygon(x, y, polygon) {
  let inside = false;
  for (let i = 0, j = polygon.length - 1; i < polygon.length; j = i++) {
    const [xi, yi] = polygon[i];
    const [xj, yj] = polygon[j];
    const intersects = yi > y !== yj > y && x < ((xj - xi) * (y - yi)) / (yj - yi) + xi;
    if (intersects) inside = !inside;
  }
  return inside;
}

function insideRoundedRect(x, y, left, top, width, height, radius) {
  const dx = Math.abs(x - left - width / 2) - (width / 2 - radius);
  const dy = Math.abs(y - top - height / 2) - (height / 2 - radius);
  return Math.hypot(Math.max(dx, 0), Math.max(dy, 0)) + Math.min(Math.max(dx, dy), 0) <= radius;
}

function sample(x, y, fullBleed) {
  if (!fullBleed && !insideRoundedRect(x, y, 20, 20, 472, 472, 112)) return [0, 0, 0, 0];

  let color;
  if (insidePolygon(x, y, POINTER)) {
    color = pointerColor(x, y);
    if (insidePolygon(x, y, FACET)) color = mix(color, [56, 189, 248], 0.28);
  } else if (
    (insideRoundedRect(x, y, 128, 132, 252, 212, 48) &&
      !insideRoundedRect(x, y, 164, 168, 180, 140, 12) &&
      !(x >= 224 && y >= 220)) ||
    Math.hypot(x - 362, y - 220) <= 18 ||
    Math.hypot(x - 224, y - 326) <= 18
  ) {
    color = signalColor(x, y);
    if (Math.hypot(x - 362, y - 220) <= 6 || Math.hypot(x - 224, y - 326) <= 6) {
      color = mix(color, [224, 242, 254], 0.9);
    }
  } else {
    const light = 0.34 * (1 - clamp(Math.hypot(x - 140, y - 100) / 420));
    color = mix(tileColor(x, y), [34, 63, 104], light);
    if (!fullBleed && !insideRoundedRect(x, y, 22, 22, 468, 468, 110)) {
      color = mix(color, [186, 230, 253], 0.24 + (0.025 - 0.24) * clamp((y - 20) / 472));
    }
  }
  return [...color, 255];
}

export function renderPng(size, { fullBleed = false } = {}) {
  if (!Number.isInteger(size) || size < 1 || size > 2048) {
    throw new RangeError('Icon size must be an integer from 1 to 2048.');
  }
  const rgba = Buffer.alloc(size * size * 4);
  const SS = 4;
  for (let y = 0; y < size; y += 1) {
    for (let x = 0; x < size; x += 1) {
      let r = 0;
      let g = 0;
      let b = 0;
      let a = 0;
      for (let sy = 0; sy < SS; sy += 1) {
        for (let sx = 0; sx < SS; sx += 1) {
          const [cr, cg, cb, ca] = sample(
            ((x + (sx + 0.5) / SS) * 512) / size,
            ((y + (sy + 0.5) / SS) * 512) / size,
            fullBleed,
          );
          r += cr * (ca / 255);
          g += cg * (ca / 255);
          b += cb * (ca / 255);
          a += ca;
        }
      }
      const n = SS * SS;
      const alpha = a / n;
      const offset = (y * size + x) * 4;
      if (alpha > 0.5) {
        const scale = 255 / alpha;
        rgba[offset] = Math.min(255, Math.round((r / n) * scale));
        rgba[offset + 1] = Math.min(255, Math.round((g / n) * scale));
        rgba[offset + 2] = Math.min(255, Math.round((b / n) * scale));
        rgba[offset + 3] = Math.min(255, Math.round(alpha));
      }
    }
  }
  return encodePng(size, size, rgba);
}

/**
 * Encodes a valid macOS .icns container using PNG-backed icon types
 * (ic07=128px, ic08=256px, ic09=512px) supported since macOS 10.7+.
 */
function encodeIcns(entries) {
  const blocks = entries.map(([ostype, pngBuf]) => {
    const header = Buffer.alloc(8);
    header.write(ostype, 0, 4, 'ascii');
    header.writeUInt32BE(8 + pngBuf.length, 4);
    return Buffer.concat([header, pngBuf]);
  });
  const totalLen = 8 + blocks.reduce((acc, b) => acc + b.length, 0);
  const root = Buffer.alloc(8);
  root.write('icns', 0, 4, 'ascii');
  root.writeUInt32BE(totalLen, 4);
  return Buffer.concat([root, ...blocks]);
}

/**
 * Encodes a valid Windows .ico container wrapping PNG frames (supported by
 * Windows Vista+ and NSIS/Explorer).
 */
function encodeIco(entries) {
  const header = Buffer.alloc(6);
  header.writeUInt16LE(0, 0); // reserved
  header.writeUInt16LE(1, 2); // type: ICO
  header.writeUInt16LE(entries.length, 4);

  const dir = Buffer.alloc(16 * entries.length);
  let dataOffset = 6 + 16 * entries.length;
  entries.forEach(([size, pngBuf], i) => {
    const base = i * 16;
    dir[base] = size >= 256 ? 0 : size;
    dir[base + 1] = size >= 256 ? 0 : size;
    dir[base + 2] = 0; // palette
    dir[base + 3] = 0; // reserved
    dir.writeUInt16LE(1, base + 4); // planes
    dir.writeUInt16LE(32, base + 6); // bpp
    dir.writeUInt32LE(pngBuf.length, base + 8);
    dir.writeUInt32LE(dataOffset, base + 12);
    dataOffset += pngBuf.length;
  });

  return Buffer.concat([header, dir, ...entries.map(([, buf]) => buf)]);
}

// Importing from the PWA generator must not produce desktop files as a side effect.
if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const OUT_DIR = resolve(process.argv[2] ?? 'apps/desktop/build/icons');
  mkdirSync(OUT_DIR, { recursive: true });

  const png32 = renderPng(32);
  const png64 = renderPng(64);
  const png128 = renderPng(128);
  const png256 = renderPng(256);
  const png512 = renderPng(512);

  writeFileSync(resolve(OUT_DIR, 'tailassist-256.png'), png256);
  writeFileSync(resolve(OUT_DIR, 'tailassist-512.png'), png512);
  writeFileSync(
    resolve(OUT_DIR, 'tailassist.icns'),
    encodeIcns([
      ['ic07', png128],
      ['ic08', png256],
      ['ic09', png512],
    ]),
  );
  writeFileSync(
    resolve(OUT_DIR, 'tailassist.ico'),
    encodeIco([
      [32, png32],
      [64, png64],
      [256, png256],
    ]),
  );

  writeFileSync(resolve(OUT_DIR, 'tailassist.svg'), renderSvg());
  process.stdout.write(`wrote desktop icons into ${OUT_DIR}\n`);
}
