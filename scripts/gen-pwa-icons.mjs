#!/usr/bin/env node
/**
 * Generates the TailAssist PWA icons (full-bleed PNGs) with zero dependencies.
 *
 * The mark is a slate tile, a sky-blue disc, and the same white pointer arrow
 * the touch cursor uses. Edges are anti-aliased with 4×4 supersampling.
 *
 * Usage: node scripts/gen-pwa-icons.mjs [outDir]
 *        (defaults to apps/web/public)
 */
import { mkdirSync, writeFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { deflateSync } from 'node:zlib';

const OUT_DIR = resolve(process.argv[2] ?? 'apps/web/public');

const BG = [11, 18, 32];
const DISC = [14, 165, 233];
const ARROW = [255, 255, 255];

// Pointer arrow, in a 24×24 box (matches apps/web/src/components/touch/TouchCursor.tsx).
const ARROW_PATH = [
  [4, 2],
  [4, 19],
  [8.6, 15.1],
  [11.6, 22],
  [14.2, 20.9],
  [11.2, 14.1],
  [17, 14],
];

const ARROW_BOX = 24;
const ARROW_SCALE = 0.42 / ARROW_BOX;
const ARROW_OFFSET = 0.5 - 0.21;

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

function chunk(type, data) {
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
    raw[y * (stride + 1)] = 0; // filter: none
    rgba.copy(raw, y * (stride + 1) + 1, y * stride, (y + 1) * stride);
  }
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // bit depth
  ihdr[9] = 6; // colour type: RGBA
  return Buffer.concat([
    Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
    chunk('IHDR', ihdr),
    chunk('IDAT', deflateSync(raw, { level: 9 })),
    chunk('IEND', Buffer.alloc(0)),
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

const ARROW_POLYGON = ARROW_PATH.map(([x, y]) => [
  ARROW_OFFSET + x * ARROW_SCALE,
  ARROW_OFFSET + y * ARROW_SCALE,
]);

function sample(u, v) {
  const dx = u - 0.5;
  const dy = v - 0.5;
  if (Math.hypot(dx, dy) <= 0.36) {
    if (insidePolygon(u, v, ARROW_POLYGON)) return ARROW;
    return DISC;
  }
  return BG;
}

function render(size) {
  const rgba = Buffer.alloc(size * size * 4);
  const SS = 4;
  for (let y = 0; y < size; y += 1) {
    for (let x = 0; x < size; x += 1) {
      let r = 0;
      let g = 0;
      let b = 0;
      for (let sy = 0; sy < SS; sy += 1) {
        for (let sx = 0; sx < SS; sx += 1) {
          const [cr, cg, cb] = sample((x + (sx + 0.5) / SS) / size, (y + (sy + 0.5) / SS) / size);
          r += cr;
          g += cg;
          b += cb;
        }
      }
      const n = SS * SS;
      const offset = (y * size + x) * 4;
      rgba[offset] = Math.round(r / n);
      rgba[offset + 1] = Math.round(g / n);
      rgba[offset + 2] = Math.round(b / n);
      rgba[offset + 3] = 255;
    }
  }
  return encodePng(size, size, rgba);
}

mkdirSync(OUT_DIR, { recursive: true });

const SIZES = [
  ['icon-192.png', 192],
  ['icon-512.png', 512],
  ['apple-touch-icon.png', 180],
];

for (const [name, size] of SIZES) {
  const file = resolve(OUT_DIR, name);
  writeFileSync(file, render(size));
  process.stdout.write(`wrote ${file} (${size}×${size})\n`);
}

// Scalable favicon / maskable source.
const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512" role="img" aria-label="TailAssist">
  <rect width="512" height="512" fill="#0b1220" />
  <circle cx="256" cy="256" r="184" fill="#0ea5e9" />
  <path
    d="M4 2 L4 19 L8.6 15.1 L11.6 22 L14.2 20.9 L11.2 14.1 L17 14 Z"
    fill="#ffffff"
    transform="translate(148.5 148.5) scale(8.96)"
  />
</svg>
`;
writeFileSync(resolve(OUT_DIR, 'icon.svg'), svg);
process.stdout.write(`wrote ${resolve(OUT_DIR, 'icon.svg')}\n`);

// Keep the script location stable for future regeneration.
void dirname(fileURLToPath(import.meta.url));
