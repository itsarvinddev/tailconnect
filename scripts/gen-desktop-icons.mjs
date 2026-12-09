#!/usr/bin/env node
/**
 * Deterministic TailAssist artwork. Zero dependencies: Node built-ins only.
 * The folded ribbon uses an analytic outline, rounded glass edges, and 4×4
 * supersampling. Every appearance shares the same geometry.
 * Usage: node scripts/gen-desktop-icons.mjs [outDir]
 */
import { mkdirSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { deflateSync } from 'node:zlib';

const clamp = (value) => Math.min(1, Math.max(0, value));
const square = (value) => value * value;
const bell = (value, width) => Math.exp(-0.5 * square(value / width));
const mix = (a, b, t) => [
  a[0] + (b[0] - a[0]) * t,
  a[1] + (b[1] - a[1]) * t,
  a[2] + (b[2] - a[2]) * t,
];

const APPEARANCES = {
  standard: {
    tile: ['#68B9FF', '#2B59D5'],
    face: ['#FFFFFF', '#C2D3FA'],
    fold: ['#7299EB', '#BED4FF'],
    depth: ['#BCD7FF', '#6592ED'],
    shade: '#234A9D',
  },
  light: {
    tile: ['#FCFDFF', '#E3EAF8'],
    face: ['#92CBFF', '#4365DB'],
    fold: ['#3658BF', '#6F91F3'],
    depth: ['#A1CFFF', '#4166CE'],
    shade: '#172F7B',
  },
  dark: {
    tile: ['#27304E', '#090D1D'],
    face: ['#C8E9FF', '#6385FC'],
    fold: ['#4464D3', '#8FACFF'],
    depth: ['#A1BFFF', '#454DB4'],
    shade: '#050919',
  },
  tinted: {
    tile: ['#404040', '#202020'],
    face: ['#FFFFFF', '#C8C8C8'],
    fold: ['#8A8A8A', '#D6D6D6'],
    depth: ['#D5D5D5', '#8F8F8F'],
    shade: '#0A0A0A',
  },
};

const WHITE = [255, 255, 255];
const ICON_VIEW = [0, 0, 512];
const MARK_VIEW = [76, 75, 360];
const TILE =
  'M256 20C344 20 417 20 454.5 57.5C492 95 492 168 492 256C492 344 492 417 454.5 454.5C417 492 344 492 256 492C168 492 95 492 57.5 454.5C20 417 20 344 20 256C20 168 20 95 57.5 57.5C95 20 168 20 256 20Z';
const HEAD = 'M136 131H376A38 38 0 0 1 414 169V181A38 38 0 0 1 376 219H329';
const LEFT = 'V244A25 25 0 0 0 183 219H136A38 38 0 0 1 98 181V169A38 38 0 0 1 136 131Z';
const SILHOUETTE = `${HEAD}A25 25 0 0 0 304 244V340A42 42 0 0 1 262 382H250A42 42 0 0 1 208 340${LEFT}`;
const FOLD_CURVE = [
  [329, 219],
  [273, 219],
  [254, 302],
  [208, 338],
];
const FOLD_EDGE = `M${FOLD_CURVE[0].join(' ')}C${FOLD_CURVE.slice(1).flat().join(' ')}`;
const FRONT_FACE = `${HEAD}${FOLD_EDGE.slice(FOLD_EDGE.indexOf('C'))}${LEFT}`;
const TILT = -6;
const angle = (TILT * Math.PI) / 180;
const cos = Math.cos(angle);
const sin = Math.sin(angle);

const lerp = (a, b, t) => a + (b - a) * t;
const rgb = (hex) => [1, 3, 5].map((index) => Number.parseInt(hex.slice(index, index + 2), 16));
const selectAppearance = (appearance) => {
  if (!Object.hasOwn(APPEARANCES, appearance))
    throw new RangeError(`Unknown appearance: ${appearance}`);
  return APPEARANCES[appearance];
};

function cubic(t, a, b, c, d) {
  const u = 1 - t;
  return u ** 3 * a + 3 * u ** 2 * t * b + 3 * u * t ** 2 * c + t ** 3 * d;
}

// Invert the vector fold curve at quarter-unit intervals so the contour can be
// sampled cheaply in the same coordinates as the analytic silhouette.
const foldColumns = (() => {
  const [right, , , left] = FOLD_CURVE;
  const columns = new Float64Array((right[0] - left[0]) * 4 + 1);
  const xs = FOLD_CURVE.map(([x]) => x);
  const ys = FOLD_CURVE.map(([, y]) => y);
  for (let i = 0; i < columns.length; i += 1) {
    const x = left[0] + i * 0.25;
    let lo = 0;
    let hi = 1;
    for (let step = 0; step < 21; step += 1) {
      const mid = (lo + hi) * 0.5;
      if (cubic(mid, ...xs) > x) lo = mid;
      else hi = mid;
    }
    columns[i] = cubic((lo + hi) * 0.5, ...ys);
  }
  return columns;
})();

function foldDistance(x, y) {
  const [right, , , left] = FOLD_CURVE;
  if (x >= right[0]) return y - right[1];
  const column = (x - left[0]) * 4;
  const index = Math.max(0, Math.floor(column));
  const start = foldColumns[index];
  const end = foldColumns[index + 1];
  return (y - lerp(start, end, column - index)) / Math.sqrt(1 + square((end - start) * 4));
}

// Exact signed distance to the mirrored outline's segments and circular arcs.
// Endpoints of arcs are already covered by the adjacent straight segments.
function markDistance(x, y) {
  const u = Math.abs(x - 256);
  const capX = u - 120;
  const capTop = y - 169;
  const capBottom = y - 181;
  const shoulderX = u - 73;
  const shoulderY = y - 244;
  const stemX = u - 6;
  const stemY = y - 340;
  let distance = Math.min(
    square(y - 131) + square(Math.max(0, capX)),
    square(u - 158) + square(Math.max(0, -capTop, capBottom)),
    square(y - 219) + square(Math.max(0, -shoulderX, capX)),
    square(u - 48) + square(Math.max(0, -shoulderY, stemY)),
    square(y - 382) + square(Math.max(0, stemX)),
  );
  let width = 158;
  if (y < 169) {
    const radius = Math.sqrt(square(capX) + square(capTop));
    if (capX > 0) distance = Math.min(distance, square(radius - 38));
    width = 120 + Math.sqrt(Math.max(0, 38 * 38 - square(capTop)));
  }
  if (capX > 0 && capBottom > 0) {
    distance = Math.min(distance, square(Math.sqrt(square(capX) + square(capBottom)) - 38));
  }
  if (shoulderX < 0 && shoulderY < 0) {
    distance = Math.min(distance, square(Math.sqrt(square(shoulderX) + square(shoulderY)) - 25));
  }
  if (stemX > 0 && stemY > 0) {
    distance = Math.min(distance, square(Math.sqrt(square(stemX) + square(stemY)) - 42));
  }
  if (y > 181 && y < 219) width = 120 + Math.sqrt(38 * 38 - square(capBottom));
  if (y >= 219 && y < 244) width = 73 - Math.sqrt(25 * 25 - square(shoulderY));
  if (y >= 244) width = 48;
  if (y > 340) width = 6 + Math.sqrt(Math.max(0, 42 * 42 - square(stemY)));
  return (y >= 131 && y <= 382 && u <= width ? -1 : 1) * Math.sqrt(distance);
}

function sample(x, y, palette, fullBleed, logo) {
  const dx = x - 256;
  const dy = y - 256;
  const edge = 236 - Math.sqrt(Math.sqrt(dx ** 4 + dy ** 4));
  if (!logo && !fullBleed && edge < 0) return [0, 0, 0, 0];

  const u = 256 + dx * cos + dy * sin;
  const v = 256 - dx * sin + dy * cos;
  let fill = mix(palette.tile[0], palette.tile[1], clamp((x * 0.64 + y * 0.85 - 49) / 665));
  if (!logo && !fullBleed && edge < 3) fill = mix(fill, WHITE, bell(edge - 0.8, 0.55) * 0.16);

  if (u < 62 || u > 461 || v < 101 || v > 440) return logo ? [0, 0, 0, 0] : [...fill, 255];

  const outline = markDistance(u, v);
  // A translucent glass thickness follows the silhouette just below the face.
  const side = markDistance(u - 3, v - 11);
  if (!logo && side > 0 && outline > 0) {
    const penumbra = markDistance(u - 6, v - 16);
    const shadow = bell(Math.max(0, penumbra), 11) * 0.21 + bell(side, 3.2) * 0.13;
    fill = mix(fill, palette.shade, shadow);
  }
  if (side <= 0) {
    fill = mix(palette.depth[0], palette.depth[1], clamp((u * 0.42 + v - 120) / 385));
    fill = mix(fill, WHITE, bell(side + 1, 1) * 0.11);
  }
  if (outline > 0) return logo && side > 0 ? [0, 0, 0, 0] : [...fill, 255];

  const fold = foldDistance(u, v);
  if (fold > 0) {
    const tuck = 1 - Math.exp(-fold / 17);
    fill = mix(palette.fold[0], palette.fold[1], clamp(0.55 * tuck + (v - 219) / 349));
    fill = mix(fill, palette.shade, Math.exp(-fold / 10) * 0.39);
  } else {
    const face = clamp((v - 134) / 310 + (u - 160) / 1350);
    fill = mix(palette.face[0], palette.face[1], face);
    const softbox = bell(v - 144 - (u - 110) * 0.12, 18);
    const rolledLip = bell(fold + 2, 1.9);
    fill = mix(fill, WHITE, 0.15 * softbox + 0.28 * rolledLip);
  }

  if (outline > -8) {
    const nx = markDistance(u + 0.45, v) - markDistance(u - 0.45, v);
    const ny = markDistance(u, v + 0.45) - markDistance(u, v - 0.45);
    const key = clamp(-0.53 * nx - 0.85 * ny);
    const bounce = clamp(0.24 * nx + 0.72 * ny);
    const glint = bell(outline + 2.2, 1.65) * (0.53 * key + 0.18 * bounce);
    fill = mix(fill, WHITE, glint);
    fill = mix(fill, palette.depth[1], bell(outline, 1.15) * 0.3 * bounce);
  }
  return [...fill, 255];
}

/** The same folded contour in a scalable icon or a background-free mark. */
export function renderSvg({ logo = false, appearance = logo ? 'light' : 'standard' } = {}) {
  const { tile, depth, face, fold, shade } = selectAppearance(appearance);
  const [x, y, extent] = logo ? MARK_VIEW : ICON_VIEW;
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="${x} ${y} ${extent} ${extent}" fill="none" role="img" aria-labelledby="title">
  <title id="title">TailAssist</title>
  <defs>
    ${
      logo
        ? ''
        : `<linearGradient id="tile" x1="54" y1="26" x2="456" y2="487" gradientUnits="userSpaceOnUse">
      <stop stop-color="${tile[0]}"/><stop offset="1" stop-color="${tile[1]}"/>
    </linearGradient>`
    }
    <linearGradient id="depth" x1="127" y1="128" x2="344" y2="391" gradientUnits="userSpaceOnUse">
      <stop stop-color="${depth[0]}"/><stop offset="1" stop-color="${depth[1]}"/>
    </linearGradient>
    <linearGradient id="face" x1="132" y1="137" x2="295" y2="350" gradientUnits="userSpaceOnUse">
      <stop stop-color="${face[0]}"/><stop offset="1" stop-color="${face[1]}"/>
    </linearGradient>
    <linearGradient id="fold" x1="204" y1="229" x2="298" y2="383" gradientUnits="userSpaceOnUse">
      <stop stop-color="${fold[0]}"/><stop offset="1" stop-color="${fold[1]}"/>
    </linearGradient>
    <linearGradient id="rim" x1="136" y1="135" x2="336" y2="357" gradientUnits="userSpaceOnUse">
      <stop stop-color="#fff" stop-opacity=".78"/><stop offset=".55" stop-color="#fff" stop-opacity=".17"/><stop offset="1" stop-color="#fff" stop-opacity=".58"/>
    </linearGradient>
    <clipPath id="silhouette"><path d="${SILHOUETTE}"/></clipPath>
    <filter id="crease" x="-35%" y="-25%" width="180%" height="160%">
      <feGaussianBlur stdDeviation="6"/>
    </filter>
    ${
      logo
        ? ''
        : `<filter id="shadow" x="-24%" y="-24%" width="160%" height="170%" color-interpolation-filters="sRGB">
      <feDropShadow dx="4" dy="12" stdDeviation="11" flood-color="${shade}" flood-opacity=".45"/>
    </filter>`
    }
  </defs>${logo ? '' : `\n  <path d="${TILE}" fill="url(#tile)"/>`}
  <g transform="rotate(${TILT} 256 256)"${logo ? '' : ' filter="url(#shadow)"'}>
    <path d="${SILHOUETTE}" transform="translate(3 11)" fill="url(#depth)"/>
    <path d="${SILHOUETTE}" fill="url(#fold)"/>
    <path d="${FOLD_EDGE}" clip-path="url(#silhouette)" filter="url(#crease)" stroke="${shade}" stroke-width="14" opacity=".63"/>
    <path d="${FRONT_FACE}" fill="url(#face)" stroke="url(#rim)" stroke-width="2" stroke-linejoin="round"/>
  </g>
</svg>
`.replaceAll(/^[\t ]+$/gm, '');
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

export function renderPng(
  size,
  { fullBleed = false, logo = false, appearance = logo ? 'light' : 'standard' } = {},
) {
  if (!Number.isInteger(size) || size < 1 || size > 2048) {
    throw new RangeError('Icon size must be an integer from 1 to 2048.');
  }
  const colors = selectAppearance(appearance);
  const palette = {
    tile: colors.tile.map(rgb),
    face: colors.face.map(rgb),
    fold: colors.fold.map(rgb),
    depth: colors.depth.map(rgb),
    shade: rgb(colors.shade),
  };
  const [originX, originY, extent] = logo ? MARK_VIEW : ICON_VIEW;
  const pixelScale = extent / size;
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
            originX + (x + (sx + 0.5) / SS) * pixelScale,
            originY + (y + (sy + 0.5) / SS) * pixelScale,
            palette,
            fullBleed,
            logo,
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
