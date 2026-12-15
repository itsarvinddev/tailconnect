#!/usr/bin/env node
/**
 * Deterministic Pointer T artwork using only Node built-ins.
 * Usage: node scripts/gen-desktop-icons.mjs [outDir]
 */
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { deflateSync } from 'node:zlib';

const mark = JSON.parse(
  readFileSync(new URL('../apps/web/src/components/pointer-t.json', import.meta.url), 'utf8'),
);
const TILE =
  'M50 1C69 1 81 1 89.5 9.7C98 18.4 99 31 99 50C99 69 99 81 90.3 89.5C81.6 98 69 99 50 99C31 99 19 99 10.5 90.3C2 81.6 1 69 1 50C1 31 1 19 9.7 10.5C18.4 2 31 1 50 1Z';
// Open the gap beside the cursor at favicon and tray sizes.
const COMPACT_T =
  'M16 8H79C96 8 96 33 79 33H46Q31 33 35 48L46.5 85C36 89 26 85 26 72V41Q26 33 19 33H16C-1 33 -1 8 16 8Z';
const APPEARANCES = {
  standard: { tile: ['#2B8BFF', '#1254FC', '#202DCE'], ...mark.dark },
  light: { tile: ['#FCFDFF', '#E3EAF8'], ...mark.light },
  dark: { tile: ['#253D75', '#091A40'], ...mark.dark },
  tinted: {
    tile: ['#404040', '#202020'],
    letter: ['#FFFFFF', '#EAEAEA'],
    pointer: ['#CFCFCF', '#ACACAC'],
  },
};
const vertical = [0.25, 0.5];
const diagonal = [0.12, 0.85];

// The foreground of a maskable icon must stay inside a circle with radius 40.
function artwork({
  logo = false,
  appearance = logo ? 'light' : 'standard',
  compact = false,
  fullBleed = false,
} = {}) {
  if (!Object.hasOwn(APPEARANCES, appearance)) {
    throw new RangeError(`Unknown appearance: ${appearance}`);
  }
  const small = compact && !logo && !fullBleed && appearance === 'standard';
  const colors = small
    ? { tile: ['#154FF4'], letter: ['#FFFFFF'], pointer: ['#77FFE1'] }
    : APPEARANCES[appearance];
  const layers = [];
  if (!logo) {
    if (fullBleed) {
      layers.push({ name: 'tile', path: 'M0 0H100V100H0V0Z', colors: colors.tile, axis: diagonal });
    } else {
      // The rounded tile has a half-unit rim on each side of its contour.
      if (!small) {
        layers.push({
          name: 'rim',
          path: TILE,
          colors: ['#86C9FF', '#204EEA'],
          axis: vertical,
          scale: 99 / 98,
        });
      }
      layers.push({
        name: 'tile',
        path: TILE,
        colors: colors.tile,
        axis: diagonal,
        scale: small ? 1 : 97 / 98,
      });
    }
  }
  const scale = logo ? 1 : small ? 0.86 : fullBleed ? 0.67 : 0.735;
  const placement = { scale, angle: mark.angle, dy: logo || small || fullBleed ? 0 : -0.25 };
  layers.push(
    {
      name: 'letter',
      path: small ? COMPACT_T : mark.letter,
      colors: colors.letter,
      axis: vertical,
      ...placement,
    },
    { name: 'pointer', path: mark.pointer, colors: colors.pointer, axis: diagonal, ...placement },
  );
  return layers;
}

function transform({ scale = 1, angle = 0, dy = 0 }) {
  const x = 50 * (1 - scale);
  return { x, y: x + dy, scale, angle };
}

export function renderSvg(options) {
  const layers = artwork(options);
  const gradients = layers
    .filter(({ colors }) => colors.length > 1)
    .map(({ name, colors, axis }) => {
      const stops = colors
        .map(
          (color, index) =>
            `      <stop offset="${index / (colors.length - 1)}" stop-color="${color}"/>`,
        )
        .join('\n');
      return `    <linearGradient id="${name}" x1="${axis[0]}" y1="0" x2="${axis[1]}" y2="1">\n${stops}\n    </linearGradient>`;
    });
  const number = (value) => Number(value.toFixed(6));
  const paths = layers.map((layer) => {
    const { x, y, scale, angle } = transform(layer);
    const fill = layer.colors.length === 1 ? layer.colors[0] : `url(#${layer.name})`;
    const matrix = [
      scale !== 1 && `translate(${number(x)} ${number(y)}) scale(${number(scale)})`,
      angle && `rotate(${angle} 46 45)`,
    ]
      .filter(Boolean)
      .join(' ');
    return `  <path fill="${fill}"${matrix ? ` transform="${matrix}"` : ''} d="${layer.path}"/>`;
  });
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100" role="img" aria-label="TailAssist">
  <title>TailAssist · Pointer T</title>${gradients.length ? `\n  <defs>\n${gradients.join('\n')}\n  </defs>` : ''}
${paths.join('\n')}
</svg>
`;
}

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

// All artwork consists of closed, absolute paths. Flatten only their straight,
// quadratic and cubic segments before filling the same outlines as the SVG.
function contour(path) {
  const points = [];
  for (const [, op, args] of path.matchAll(/([A-Z])([^A-Z]*)/g)) {
    const v = args.trim().split(/\s+/).map(Number);
    const [x, y] = points.at(-1) ?? [0, 0];
    if (op === 'M' || op === 'L') points.push(v);
    else if (op === 'H') points.push([v[0], y]);
    else if (op === 'V') points.push([x, v[0]]);
    else if (op === 'Z') points.push(points[0]);
    else if (op === 'Q' || op === 'C') {
      for (let i = 1; i <= 48; i++) {
        const t = i / 48,
          u = 1 - t;
        const coord = (a, j) =>
          op === 'Q'
            ? u * u * a + 2 * u * t * v[j] + t * t * v[j + 2]
            : u ** 3 * a + 3 * u * u * t * v[j] + 3 * u * t * t * v[j + 2] + t ** 3 * v[j + 4];
        points.push([coord(x, 0), coord(y, 1)]);
      }
    } else throw new Error(`Unexpected icon command ${op}`);
  }
  return points;
}

// Map each scanline to pairs of edge crossings. A sample stores which layer
// covers it, including the transparent background at index zero.
function paint(layer, id, buffer, width) {
  const points = contour(layer.path);
  const { x, y, angle, scale } = transform(layer);
  const cos = Math.cos((angle * Math.PI) / 180),
    sin = Math.sin((angle * Math.PI) / 180);
  const vertices = points.map(([u, v]) => [
    ((x + scale * (46 + (u - 46) * cos - (v - 45) * sin)) * width) / 100,
    ((y + scale * (45 + (u - 46) * sin + (v - 45) * cos)) * width) / 100,
  ]);
  const rows = Array.from({ length: width }, () => []);
  for (let i = 1; i < vertices.length; i++) {
    const [x0, y0] = vertices[i - 1],
      [x1, y1] = vertices[i];
    const start = Math.ceil(Math.min(y0, y1) - 0.5);
    const end = Math.ceil(Math.max(y0, y1) - 0.5);
    for (let row = start; row < end; row++) {
      rows[row].push(Math.ceil(x0 + ((row + 0.5 - y0) * (x1 - x0)) / (y1 - y0) - 0.5));
    }
  }
  for (const [row, edges] of rows.entries()) {
    edges.sort((a, b) => a - b);
    for (let i = 0; i < edges.length; i += 2)
      buffer.fill(id, row * width + edges[i], row * width + edges[i + 1]);
  }

  // SVG gradients use the path's pre-rotation bounding box.
  const xs = points.map((p) => p[0]),
    ys = points.map((p) => p[1]);
  const left = Math.min(...xs),
    top = Math.min(...ys);
  const w = Math.max(...xs) - left,
    h = Math.max(...ys) - top;
  const [from, to] = layer.axis,
    slope = to - from;
  const stops = layer.colors.map((hex) =>
    [1, 3, 5].map((index) => Number.parseInt(hex.slice(index, index + 2), 16)),
  );
  return (px, py) => {
    if (stops.length === 1) return stops[0];
    const u = (px - x) / scale - 46,
      v = (py - y) / scale - 45;
    const a = (46 + u * cos + v * sin - left) / w,
      b = (45 - u * sin + v * cos - top) / h;
    const t =
      Math.max(0, Math.min(1, ((a - from) * slope + b) / (slope * slope + 1))) * (stops.length - 1);
    const i = Math.min(stops.length - 2, Math.floor(t));
    return stops[i].map((start, j) => start + (stops[i + 1][j] - start) * (t - i));
  };
}

export function renderPng(size, options = {}) {
  if (!Number.isInteger(size) || size < 1 || size > 2048) {
    throw new RangeError('Icon size must be an integer from 1 to 2048.');
  }
  const ss = 4,
    width = size * ss;
  const cover = new Uint8Array(width * width);
  const layers = artwork({ compact: size <= 20, ...options });
  const shades = layers.map((layer, i) => paint(layer, i + 1, cover, width));
  const rgba = Buffer.alloc(size * size * 4);
  const counts = new Uint8Array(layers.length + 1);
  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      counts.fill(0);
      for (let sy = 0; sy < ss; sy++) {
        const start = (y * ss + sy) * width + x * ss;
        for (let sx = 0; sx < ss; sx++) counts[cover[start + sx]]++;
      }
      const samples = ss * ss - counts[0];
      if (!samples) continue;
      const offset = (y * size + x) * 4;
      let r = 0,
        g = 0,
        b = 0;
      for (let i = 0; i < layers.length; i++) {
        const count = counts[i + 1];
        if (!count) continue;
        const color = shades[i](((x + 0.5) * 100) / size, ((y + 0.5) * 100) / size);
        r += color[0] * count;
        g += color[1] * count;
        b += color[2] * count;
      }
      rgba[offset] = Math.round(r / samples);
      rgba[offset + 1] = Math.round(g / samples);
      rgba[offset + 2] = Math.round(b / samples);
      rgba[offset + 3] = Math.round((255 * samples) / (ss * ss));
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

  const png16 = renderPng(16);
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
      ['icp4', png16],
      ['icp5', png32],
      ['ic07', png128],
      ['ic08', png256],
      ['ic09', png512],
      ['ic10', renderPng(1024)],
    ]),
  );
  writeFileSync(
    resolve(OUT_DIR, 'tailassist.ico'),
    encodeIco([
      [16, png16],
      [32, png32],
      [48, renderPng(48)],
      [64, png64],
      [256, png256],
    ]),
  );

  writeFileSync(resolve(OUT_DIR, 'tailassist.svg'), renderSvg());
  writeFileSync(resolve(OUT_DIR, 'tailassist-mark.svg'), renderSvg({ logo: true }));
  writeFileSync(resolve(OUT_DIR, 'tailassist-mark-1024.png'), renderPng(1024, { logo: true }));
  for (const appearance of Object.keys(APPEARANCES)) {
    writeFileSync(
      resolve(OUT_DIR, `tailassist-${appearance}-1024.png`),
      renderPng(1024, { appearance, fullBleed: true }),
    );
  }
  process.stdout.write(`wrote desktop icons into ${OUT_DIR}\n`);
}
