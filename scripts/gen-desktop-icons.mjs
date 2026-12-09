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
import { deflateSync } from 'node:zlib';

const OUT_DIR = resolve(process.argv[2] ?? 'apps/desktop/build/icons');

const BG = [11, 18, 32];
const DISC = [14, 165, 233];
const ARROW = [255, 255, 255];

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
const ARROW_POLYGON = ARROW_PATH.map(([x, y]) => [
  ARROW_OFFSET + x * ARROW_SCALE,
  ARROW_OFFSET + y * ARROW_SCALE,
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

function insideRoundedRect(u, v, pad, radius) {
  const x = Math.abs(u - 0.5);
  const y = Math.abs(v - 0.5);
  const half = 0.5 - pad;
  if (x > half || y > half) return false;
  const inner = half - radius;
  if (x <= inner || y <= inner) return true;
  return Math.hypot(x - inner, y - inner) <= radius;
}

function sample(u, v) {
  if (!insideRoundedRect(u, v, 0.04, 0.2)) return [0, 0, 0, 0];
  const dx = u - 0.5;
  const dy = v - 0.5;
  if (Math.hypot(dx, dy) <= 0.34) {
    if (insidePolygon(u, v, ARROW_POLYGON)) return [...ARROW, 255];
    return [...DISC, 255];
  }
  return [...BG, 255];
}

function renderPng(size) {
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
            (x + (sx + 0.5) / SS) / size,
            (y + (sy + 0.5) / SS) / size,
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

const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512" role="img" aria-label="TailAssist">
  <rect x="20" y="20" width="472" height="472" rx="102" fill="#0b1220" />
  <circle cx="256" cy="256" r="174" fill="#0ea5e9" />
  <path
    d="M4 2 L4 19 L8.6 15.1 L11.6 22 L14.2 20.9 L11.2 14.1 L17 14 Z"
    fill="#ffffff"
    transform="translate(148.5 148.5) scale(8.96)"
  />
</svg>
`;
writeFileSync(resolve(OUT_DIR, 'tailassist.svg'), svg);
process.stdout.write(`wrote desktop icons into ${OUT_DIR}\n`);
