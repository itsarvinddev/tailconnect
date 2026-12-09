#!/usr/bin/env node
/**
 * Deterministic TailAssist artwork. Zero dependencies: Node built-ins only.
 * Desktop and PWA rasters use the same orthographic scene, with bevelled glass,
 * analytic surface normals, soft studio reflections and 4×4 supersampling.
 * Usage: node scripts/gen-desktop-icons.mjs [outDir]
 */
import { mkdirSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { deflateSync } from 'node:zlib';

const clamp = (value) => Math.min(1, Math.max(0, value));
const mix = (a, b, t) => [
  a[0] + (b[0] - a[0]) * t,
  a[1] + (b[1] - a[1]) * t,
  a[2] + (b[2] - a[2]) * t,
];
const add = (color, light, amount) => [
  color[0] + light[0] * amount,
  color[1] + light[1] * amount,
  color[2] + light[2] * amount,
];
const dim = (color, amount) => color.map((channel) => channel * (1 - amount));
const smooth = (start, end, value) => {
  const t = clamp((value - start) / (end - start));
  return t * t * (3 - 2 * t);
};
const bell = (value, width) => Math.exp(-0.5 * (value / width) ** 2);

const TILE_RADIUS = 236;
const BEVEL = 5;
const DEPTH = 23;

// The two pieces share the same orientation. These are the local X, Y and Z
// axes after tilting the glass toward the viewer and turning it counterclockwise.
const radians = (degrees) => (degrees * Math.PI) / 180;
const sx = Math.sin(radians(23));
const cx = Math.cos(radians(23));
const sy = Math.sin(radians(-25));
const cy = Math.cos(radians(-25));
const sz = Math.sin(radians(-13));
const cz = Math.cos(radians(-13));
const U = [cz * cy, sz * cy, -sy];
const V = [cz * sy * sx - sz * cx, sz * sy * sx + cz * cx, cy * sx];
const N = [cz * sy * cx + sz * sx, sz * sy * cx - cz * sx, cy * cx];
const RAY_U = U[2] / N[2];
const RAY_V = V[2] / N[2];
const RAY_TRAVEL = DEPTH * Math.hypot(RAY_U, RAY_V);

const FRONT = {
  x: 289,
  y: 280,
  halfWidth: 120,
  halfHeight: 78,
  corner: 22,
  ice: [104, 229, 241],
  tint: [38, 114, 226],
  edge: [24, 84, 174],
  light: [151, 242, 255],
};
const REAR = {
  x: 208,
  y: 221,
  halfWidth: 113,
  halfHeight: 73,
  corner: 20,
  ice: [76, 118, 230],
  tint: [31, 46, 127],
  edge: [34, 42, 127],
  light: [132, 161, 255],
};
const CAMERA_BODY = { halfWidth: 41, halfHeight: 31, corner: 13 };
const CAMERA_FLARE = { nearX: 14, farX: 60, nearY: 9, farY: 22, radius: 6 };
const CAMERA_PATH =
  'M-48 -31H8Q21 -31 21 -18V-13L58 -26Q66 -29 66 -20V20Q66 29 58 26L21 13V18Q21 31 8 31H-48Q-61 31 -61 18V-18Q-61 -31 -48 -31Z';

// Cubic approximation of the fourth-power squircle used by the raster sampler.
const TILE =
  'M256 20C344 20 417 20 454.5 57.5C492 95 492 168 492 256C492 344 492 417 454.5 454.5C417 492 344 492 256 492C168 492 95 492 57.5 454.5C20 417 20 344 20 256C20 168 20 95 57.5 57.5C95 20 168 20 256 20Z';
const round = (value) => Number(value.toFixed(3));

function vectorPrism(prism, material, details = '') {
  const { x, y, halfWidth: w, halfHeight: h, corner } = prism;
  const pose = [U[0], U[1], V[0], V[1], x, y].map(round).join(' ');
  const dx = RAY_U * DEPTH;
  const dy = RAY_V * DEPTH;
  const a = w - corner;
  const b = h - corner;
  const side = `M${-a} ${-b}H${a}L${round(a + dx)} ${round(-b + dy)}V${round(b + dy)}H${round(-a + dx)}L${-a} ${b}Z`;
  const inner = 7;

  return `<g transform="matrix(${pose})">
      <path d="${side}" fill="url(#${material}-side)" stroke="url(#${material}-side)" stroke-width="${2 * corner}" stroke-linejoin="round"/>
      <rect x="${-w}" y="${-h}" width="${2 * w}" height="${2 * h}" rx="${corner}" fill="url(#${material}-face)"/>
      <rect x="${1 - w}" y="${1 - h}" width="${2 * (w - 1)}" height="${2 * (h - 1)}" rx="${corner - 1}" stroke="url(#${material}-rim)" stroke-width="2"/>
      <rect x="${inner - w}" y="${inner - h}" width="${2 * (w - inner)}" height="${2 * (h - inner)}" rx="${corner - inner}" stroke="url(#catchlight)" stroke-width="1.7"/>${details ? `\n      ${details}` : ''}
    </g>`;
}

/** A vector interpretation of the same projected sculpture for scalable icons. */
export function renderSvg() {
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512" fill="none" role="img" aria-labelledby="title">
  <title id="title">TailAssist</title>
  <defs>
    <radialGradient id="tile" cx="210" cy="155" r="372" gradientUnits="userSpaceOnUse">
      <stop stop-color="#17243E"/><stop offset=".56" stop-color="#131C30"/><stop offset="1" stop-color="#090E1A"/>
    </radialGradient>
    <linearGradient id="tile-rim" x1="98" y1="20" x2="426" y2="492" gradientUnits="userSpaceOnUse">
      <stop stop-color="#52698A" stop-opacity=".72"/><stop offset=".46" stop-color="#405575" stop-opacity=".35"/><stop offset="1" stop-color="#1B2B47" stop-opacity=".48"/>
    </linearGradient>
    <linearGradient id="rear-side" x2=".8" y2="1">
      <stop stop-color="#3C58B4"/><stop offset=".7" stop-color="#293A92"/><stop offset="1" stop-color="#232F76"/>
    </linearGradient>
    <linearGradient id="rear-face" x2=".8" y2="1">
      <stop stop-color="#80A7F6"/><stop offset=".47" stop-color="#3F59B8"/><stop offset="1" stop-color="#26377B"/>
    </linearGradient>
    <linearGradient id="rear-rim" x2="1" y2="1">
      <stop stop-color="#98BCF5"/><stop offset=".45" stop-color="#6789E7" stop-opacity=".48"/><stop offset="1" stop-color="#8999FF" stop-opacity=".62"/>
    </linearGradient>
    <linearGradient id="front-side" x2="1" y2=".8">
      <stop stop-color="#52B8CB"/><stop offset=".46" stop-color="#2769AE"/><stop offset="1" stop-color="#2463B5"/>
    </linearGradient>
    <linearGradient id="front-face" x2=".83" y2="1">
      <stop stop-color="#A1F6FA"/><stop offset=".27" stop-color="#76D7F1"/><stop offset=".62" stop-color="#4DA9E9"/><stop offset="1" stop-color="#2964CA"/>
    </linearGradient>
    <linearGradient id="front-rim" x2="1" y2="1">
      <stop stop-color="#CEFCFF"/><stop offset=".49" stop-color="#9EEBFF" stop-opacity=".8"/><stop offset="1" stop-color="#72B5FF" stop-opacity=".37"/>
    </linearGradient>
    <linearGradient id="catchlight" x2=".62" y2="1">
      <stop stop-color="#E2F9FF" stop-opacity=".34"/><stop offset=".45" stop-color="#A4D7FF" stop-opacity=".07"/><stop offset="1" stop-color="#A4D7FF" stop-opacity=".34"/>
    </linearGradient>
    <linearGradient id="camera" x2=".76" y2="1">
      <stop stop-color="#183C78"/><stop offset=".48" stop-color="#225695"/><stop offset="1" stop-color="#2B79BB"/>
    </linearGradient>
    <linearGradient id="camera-rim" x2=".55" y2="1">
      <stop stop-color="#244B90"/><stop offset=".5" stop-color="#72B3DE"/><stop offset="1" stop-color="#AEF3FF"/>
    </linearGradient>
    <radialGradient id="lens" cx=".38" cy=".32" r=".65">
      <stop stop-color="#E7FFFF"/><stop offset=".38" stop-color="#85D9FF"/><stop offset="1" stop-color="#2B77B8"/>
    </radialGradient>
    <filter id="shadow" x="-18%" y="-18%" width="146%" height="151%" color-interpolation-filters="sRGB">
      <feDropShadow dx="5" dy="11" stdDeviation="9" flood-color="#020713" flood-opacity=".58"/>
    </filter>
  </defs>
  <path d="${TILE}" fill="url(#tile)" stroke="url(#tile-rim)" stroke-width="1.5"/>
  <g filter="url(#shadow)">
    ${vectorPrism(REAR, 'rear')}
    ${vectorPrism(
      FRONT,
      'front',
      `<g transform="translate(0 -4)">
        <path d="${CAMERA_PATH}" fill="url(#camera)" stroke="url(#camera-rim)" stroke-width="2.6"/>
        <circle cx="-22" cy="0" r="12.5" fill="#2B619C"/>
        <circle cx="-22" cy="0" r="8" fill="url(#lens)"/>
      </g>`,
    )}
  </g>
</svg>
`;
}

function localPoint(x, y, pane) {
  const dx = x - pane.x;
  const dy = y - pane.y;
  const z = -(dx * N[0] + dy * N[1]) / N[2];
  return [dx * U[0] + dy * U[1] + z * U[2], dx * V[0] + dy * V[1] + z * V[2]];
}

function outline(u, v, { halfWidth, halfHeight, corner }) {
  const x = Math.abs(u) - halfWidth + corner;
  const y = Math.abs(v) - halfHeight + corner;
  const a = Math.max(0, x);
  const b = Math.max(0, y);
  return Math.sqrt(a * a + b * b) + Math.min(0, Math.max(x, y)) - corner;
}

// Intersect the viewing ray with a filleted extrusion of the rounded rectangle.
// The normal comes from the circular bevel profile and the silhouette gradient.
function glassHit(u, v, prism) {
  const face = outline(u, v, prism);
  if (face < -BEVEL) return { u, v, depth: 0, nx: N[0], ny: N[1], nz: N[2], inset: -face };
  if (face > RAY_TRAVEL) return null;

  let depth = 0;
  for (let step = 0; step < 34; step += 1) {
    const a = u - depth * RAY_U;
    const b = v - depth * RAY_V;
    const wall = outline(a, b, prism) + BEVEL;
    const cap = Math.abs(depth - DEPTH / 2) - (DEPTH / 2 - BEVEL);
    const w = Math.max(wall, 0);
    const c = Math.max(cap, 0);
    const length = Math.sqrt(w * w + c * c);
    const distance = length - BEVEL;
    if (distance < 0.007) {
      const px = Math.abs(a) - prism.halfWidth + prism.corner;
      const py = Math.abs(b) - prism.halfHeight + prism.corner;
      const ox = Math.max(0, px);
      const oy = Math.max(0, py);
      const cornerLength = Math.sqrt(ox * ox + oy * oy);
      const gx = cornerLength ? (Math.sign(a) * ox) / cornerLength : px > py ? Math.sign(a) : 0;
      const gy = cornerLength ? (Math.sign(b) * oy) / cornerLength : py >= px ? Math.sign(b) : 0;
      const side = w / length;
      const top = (depth < DEPTH / 2 ? c : -c) / length;
      return {
        u: a,
        v: b,
        depth,
        nx: gx * side * U[0] + gy * side * V[0] + top * N[0],
        ny: gx * side * U[1] + gy * side * V[1] + top * N[1],
        nz: gx * side * U[2] + gy * side * V[2] + top * N[2],
        inset: BEVEL - wall,
      };
    }
    depth += distance * N[2];
    if (depth > DEPTH) return null;
  }
  return null;
}

function shadow(u, v, prism, amount) {
  const penumbra = smooth(-8, 24, outline(u - 8, v - 17, prism));
  const contact = smooth(-3, 7, outline(u - 3, v - 6, prism));
  return amount * (0.7 * (1 - penumbra) + 0.3 * (1 - contact));
}

function glassColor(hit, prism, transmitted, front) {
  const { u, v, nx, ny, nz, inset, depth } = hit;
  const gradient = clamp(0.46 + u * 0.0036 + v * 0.005);
  const frost = mix(prism.ice, prism.tint, gradient);
  const body = mix(frost, transmitted, front ? 0.19 : 0.09);
  const thickness = smooth(1, 18, depth);
  let color = mix(body, prism.edge, thickness * 0.9);

  // A wide softbox and a narrow strip are reflected off the fillets. The
  // broader wash on the flat face follows the panes' tilted surface.
  const rx = 2 * nz * nx;
  const ry = 2 * nz * ny;
  const key = bell(rx + 0.4, 0.28) * bell(ry + 0.86, 0.15);
  const strip = bell(rx + 0.93, 0.09) * bell(ry + 0.07, 0.31);
  const bounce = bell(rx - 0.72, 0.38) * bell(ry - 0.47, 0.29);
  const wash = bell(v + prism.halfHeight * 0.83 + u * 0.16, 17) * (1 - thickness);
  color = add(color, [171, 219, 252], 0.54 * key + 0.27 * strip + 0.25 * wash);
  color = add(color, prism.light, 0.28 * bounce + 0.18 * (1 - clamp(nz)) ** 3);

  const innerEdge = bell(inset - 8.1, 0.95) * (1 - thickness);
  const edgeLight = 0.045 + 0.095 * smooth(-25, 72, v - u * 0.12);
  return add(color, prism.light, innerEdge * edgeLight);
}

function backdrop(x, y, edge, fullBleed) {
  const falloff = clamp((y + x * 0.32) / 620);
  const studio = bell(x - 237, 156) * bell(y - 211, 159);
  let color = add(mix([16, 24, 43], [9, 14, 26], falloff), [8, 13, 24], studio * 0.64);
  color = add(color, [2, 7, 18], bell(x - 331, 96) * bell(y - 341, 73) * 0.32);
  if (!fullBleed && edge < 5) {
    const facing = clamp(0.45 + (256 - x) / 600 + (256 - y) / 420);
    const rim = bell(edge - 0.95, 0.65) * (0.1 + 0.46 * facing);
    color = add(color, [72, 94, 124], rim);
  }
  return color;
}

function cameraDistance(u, v) {
  const body = outline(u + 20, v, CAMERA_BODY);
  const { nearX, farX, nearY, farY, radius } = CAMERA_FLARE;
  const x = u - nearX;
  const y = Math.abs(v);
  const dx = farX - nearX;
  const dy = farY - nearY;
  const t = clamp((x * dx + (y - nearY) * dy) / (dx * dx + dy * dy));
  const slanted = (x - dx * t) ** 2 + (y - nearY - dy * t) ** 2;
  const near = x * x + Math.max(0, y - nearY) ** 2;
  const far = (x - dx) ** 2 + Math.max(0, y - farY) ** 2;
  const inside = x >= 0 && x <= dx && (y - nearY) * dx <= x * dy;
  const flare = Math.sqrt(Math.min(slanted, near, far)) * (inside ? -1 : 1) - radius;
  const blend = Math.max(0, 6 - Math.abs(body - flare));
  return Math.min(body, flare) - (blend * blend) / 24;
}

function cameraColor(color, u, v) {
  // A video camera is etched into the glass. Its concave edge catches the
  // studio light on the lower lip while a lens glints from inside the recess.
  const distance = cameraDistance(u, v);
  if (distance > 4) return color;

  const coverage = 1 - smooth(-2.8, 2.6, distance);
  const glass = mix([22, 53, 112], [36, 115, 179], clamp((v + u * 0.2 + 32) / 65));
  let surface = mix(color, glass, coverage * 0.95);
  if (distance > -4) {
    const normal = cameraDistance(u, v + 0.4) - cameraDistance(u, v - 0.4);
    const lip = bell(distance - 0.35, 1.2) * clamp(0.07 + 0.5 * normal);
    surface = add(surface, [142, 209, 251], lip);
  }

  const lens = Math.hypot(u + 22, v);
  if (lens > 26 || distance >= -4) return surface;
  surface = add(surface, [85, 209, 249], bell(lens, 13) * 0.13);
  const lensRim = bell(lens - 11.5, 0.8) * clamp(0.19 + v * 0.012);
  surface = add(surface, [111, 202, 255], lensRim);
  const core = 1 - smooth(5.8, 8.2, lens);
  const catchlight = bell(Math.hypot(u + 24.8, v + 2.4), 3.3);
  return mix(surface, add([71, 155, 218], [157, 112, 83], catchlight), core);
}

function sample(x, y, fullBleed) {
  const dx = Math.abs(x - 256);
  const dy = Math.abs(y - 256);
  const edge = TILE_RADIUS - Math.sqrt(Math.sqrt(dx ** 4 + dy ** 4));
  if (edge < 0 && !fullBleed) return [0, 0, 0, 0];

  let color = backdrop(x, y, edge, fullBleed);
  if (x > 77 && x < 454 && y > 88 && y < 439) {
    const [ru, rv] = localPoint(x, y, REAR);
    const [fu, fv] = localPoint(x, y, FRONT);
    color = dim(color, shadow(ru, rv, REAR, 0.44) + shadow(fu, fv, FRONT, 0.39));
    const front = glassHit(fu, fv, FRONT);
    const shade = shadow(fu, fv, FRONT, 0.32);
    const rear = front
      ? glassHit(ru - 3 - front.nx * 4, rv + 3 - front.ny * 4, REAR)
      : glassHit(ru, rv, REAR);
    if (rear) color = glassColor(rear, REAR, color, false);
    color = dim(color, shade);
    if (front) {
      color = glassColor(front, FRONT, color, true);
      if (front.depth === 0) color = cameraColor(color, front.u, front.v + 4);
    }
  }
  return [...color.map((channel) => Math.min(255, Math.max(0, channel))), 255];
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
