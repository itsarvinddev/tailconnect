#!/usr/bin/env node
/**
 * Deterministic TailAssist artwork. Zero dependencies: Node built-ins only.
 * Geometry is shared by SVG, desktop and PWA output; raster surfaces use analytic
 * signed distances, height-field normals, Blinn–Phong lighting and 4×4 sampling.
 * Usage: node scripts/gen-desktop-icons.mjs [outDir]
 */
import { mkdirSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { deflateSync } from 'node:zlib';

// Keep this 512-unit silhouette and the matching BrandLogo.tsx geometry intact.
const FRAME_PATH =
  'M176 132H332A48 48 0 0 1 380 180V220A18 18 0 0 1 344 220V180A12 12 0 0 0 332 168H176A12 12 0 0 0 164 180V296A12 12 0 0 0 176 308H224A18 18 0 0 1 224 344H176A48 48 0 0 1 128 296V180A48 48 0 0 1 176 132Z';
const TUBE_PATH =
  'M224 326H176A30 30 0 0 1 146 296V180A30 30 0 0 1 176 150H332A30 30 0 0 1 362 180V220';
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

/** Vector counterpart of the raster materials: bevel, tubing, pearls, facets. */
export function renderSvg() {
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512" fill="none" role="img" aria-labelledby="title">
  <title id="title">TailAssist</title>
  <defs>
    <linearGradient id="chassis" x1="68" y1="24" x2="424" y2="496" gradientUnits="userSpaceOnUse">
      <stop stop-color="#273E5C"/><stop offset=".18" stop-color="#13223C"/><stop offset=".62" stop-color="#0B1529"/><stop offset="1" stop-color="#030711"/>
    </linearGradient>
    <linearGradient id="rim" x1="80" y1="20" x2="390" y2="492" gradientUnits="userSpaceOnUse">
      <stop stop-color="#D0EAF5" stop-opacity=".7"/><stop offset=".32" stop-color="#7B9FBF" stop-opacity=".22"/><stop offset=".68" stop-color="#12233C" stop-opacity="0"/><stop offset="1" stop-color="#6383B0" stop-opacity=".14"/>
    </linearGradient>
    <radialGradient id="dish" cx="188" cy="130" r="384" gradientUnits="userSpaceOnUse">
      <stop stop-color="#213855"/><stop offset=".55" stop-color="#101C32"/><stop offset="1" stop-color="#080F20"/>
    </radialGradient>
    <radialGradient id="bounce" cx="182" cy="190" r="212" gradientUnits="userSpaceOnUse">
      <stop stop-color="#0EA5E9" stop-opacity=".15"/><stop offset="1" stop-color="#0EA5E9" stop-opacity="0"/>
    </radialGradient>
    <radialGradient id="indigo-bounce" cx="353" cy="275" r="159" gradientUnits="userSpaceOnUse">
      <stop stop-color="#6366F1" stop-opacity=".14"/><stop offset="1" stop-color="#6366F1" stop-opacity="0"/>
    </radialGradient>
    <linearGradient id="signal" x1="132" y1="132" x2="370" y2="222" gradientUnits="userSpaceOnUse">
      <stop stop-color="#38BDF8"/><stop offset=".5" stop-color="#0EA5E9"/><stop offset="1" stop-color="#6366F1"/>
    </linearGradient>
    <linearGradient id="tube-side" x1="145" y1="132" x2="357" y2="340" gradientUnits="userSpaceOnUse">
      <stop stop-color="#075574"/><stop offset=".5" stop-color="#063D89"/><stop offset="1" stop-color="#27226F"/>
    </linearGradient>
    <radialGradient id="pearl" cx=".3" cy=".24" r=".82" gradientUnits="objectBoundingBox">
      <stop stop-color="#FFFFFF"/><stop offset=".48" stop-color="#EDFDFF"/><stop offset=".66" stop-color="#A6EDFF"/><stop offset=".83" stop-color="#59B5EF"/><stop offset="1" stop-color="#4556B5"/>
    </radialGradient>
    <linearGradient id="pointer-side" x1="251" y1="252" x2="353" y2="395" gradientUnits="userSpaceOnUse">
      <stop stop-color="#70B9D9"/><stop offset=".5" stop-color="#35799E"/><stop offset="1" stop-color="#3F438E"/>
    </linearGradient>
    <linearGradient id="pointer" x1="244" y1="230" x2="325" y2="394" gradientUnits="userSpaceOnUse">
      <stop stop-color="#F0FDFF"/><stop offset=".42" stop-color="#D2F4FF"/><stop offset="1" stop-color="#98C7EF"/>
    </linearGradient>
    <linearGradient id="facet" x1="262" y1="244" x2="354" y2="377" gradientUnits="userSpaceOnUse">
      <stop stop-color="#B9EFFF"/><stop offset=".5" stop-color="#83C9F7"/><stop offset="1" stop-color="#7E8FE0"/>
    </linearGradient>
    <linearGradient id="pointer-edge" x1="244" y1="230" x2="351" y2="387" gradientUnits="userSpaceOnUse">
      <stop stop-color="#FFFFFF" stop-opacity=".95"/><stop offset=".48" stop-color="#E3FAFF" stop-opacity=".7"/><stop offset="1" stop-color="#BFCFFF" stop-opacity=".16"/>
    </linearGradient>
    <clipPath id="tile-clip"><rect x="20" y="20" width="472" height="472" rx="112"/></clipPath>
    <clipPath id="pointer-clip"><path d="${polygonPath(POINTER)}"/></clipPath>
    <filter id="tube-shadow" x="-30%" y="-30%" width="170%" height="180%" color-interpolation-filters="sRGB">
      <feDropShadow dx="6" dy="12" stdDeviation="9" flood-color="#010410" flood-opacity=".72"/>
      <feDropShadow dx="1" dy="4" stdDeviation="2" flood-color="#010511" flood-opacity=".55"/>
    </filter>
    <filter id="tube-glow" x="-30%" y="-35%" width="160%" height="180%" color-interpolation-filters="sRGB">
      <feGaussianBlur stdDeviation="9"/>
    </filter>
    <filter id="chassis-surface" x="-10%" y="-10%" width="120%" height="120%" color-interpolation-filters="sRGB">
      <feGaussianBlur in="SourceAlpha" stdDeviation="6" result="height"/>
      <feDiffuseLighting in="height" surfaceScale="12" diffuseConstant=".65" lighting-color="#FFFFFF" result="diffuse">
        <feDistantLight azimuth="232" elevation="48"/>
      </feDiffuseLighting>
      <feComposite in="diffuse" in2="SourceGraphic" operator="arithmetic" k1=".8" k2="0" k3=".6" k4="0" result="lit"/>
      <feSpecularLighting in="height" surfaceScale="12" specularConstant=".3" specularExponent="30" lighting-color="#B8DDF3" result="specular">
        <feDistantLight azimuth="232" elevation="48"/>
      </feSpecularLighting>
      <feComposite in="specular" in2="SourceAlpha" operator="in" result="reflection"/>
      <feBlend in="lit" in2="reflection" mode="screen" result="surface"/>
      <feComposite in="surface" in2="SourceAlpha" operator="in"/>
    </filter>
    <filter id="tube-surface" x="-15%" y="-15%" width="130%" height="130%" color-interpolation-filters="sRGB">
      <feGaussianBlur in="SourceAlpha" stdDeviation="6" result="height"/>
      <feDiffuseLighting in="height" surfaceScale="24" diffuseConstant=".8" lighting-color="#FFFFFF" result="diffuse">
        <feDistantLight azimuth="232" elevation="48"/>
      </feDiffuseLighting>
      <feComposite in="diffuse" in2="SourceGraphic" operator="arithmetic" k1=".8" k2="0" k3=".3" k4="0" result="lit"/>
      <feSpecularLighting in="height" surfaceScale="24" specularConstant=".75" specularExponent="36" lighting-color="#DDF7FF" result="specular">
        <feDistantLight azimuth="232" elevation="48"/>
      </feSpecularLighting>
      <feComposite in="specular" in2="SourceAlpha" operator="in" result="reflection"/>
      <feBlend in="lit" in2="reflection" mode="screen" result="surface"/>
      <feComposite in="surface" in2="SourceAlpha" operator="in"/>
    </filter>
    <filter id="dish-soft" x="-10%" y="-10%" width="120%" height="120%"><feGaussianBlur stdDeviation="3"/></filter>
    <filter id="pointer-shadow" x="-65%" y="-45%" width="240%" height="220%" color-interpolation-filters="sRGB">
      <feDropShadow dx="10" dy="19" stdDeviation="11" flood-color="#010413" flood-opacity=".6"/>
      <feDropShadow dx="3" dy="7" stdDeviation="3" flood-color="#020719" flood-opacity=".54"/>
    </filter>
    <filter id="pearl-glow" x="-125%" y="-125%" width="350%" height="350%" color-interpolation-filters="sRGB">
      <feDropShadow dx="0" dy="1" stdDeviation="4" flood-color="#7DD3FC" flood-opacity=".6"/>
    </filter>
  </defs>
  <g clip-path="url(#tile-clip)">
    <rect x="20" y="20" width="472" height="472" rx="112" fill="url(#chassis)" filter="url(#chassis-surface)"/>
    <rect x="34" y="33" width="444" height="444" rx="98" fill="url(#dish)" filter="url(#dish-soft)"/>
    <rect x="35" y="34" width="442" height="442" rx="97" stroke="#020815" stroke-opacity=".35" stroke-width="2" filter="url(#dish-soft)"/>
    <rect x="20.8" y="20.8" width="470.4" height="470.4" rx="111.2" stroke="url(#rim)" stroke-width="1.6"/>
    <rect x="20" y="20" width="472" height="472" fill="url(#bounce)"/>
    <rect x="20" y="20" width="472" height="472" fill="url(#indigo-bounce)"/>
    <path d="${TUBE_PATH}" transform="translate(0 6)" stroke="url(#signal)" stroke-width="37" stroke-linecap="round" opacity=".33" filter="url(#tube-glow)"/>
    <g filter="url(#tube-shadow)">
      <path d="${FRAME_PATH}" transform="translate(1.5 5)" fill="url(#tube-side)"/>
      <path d="${FRAME_PATH}" fill="url(#signal)" filter="url(#tube-surface)"/>
      <g filter="url(#pearl-glow)">
        <circle cx="362" cy="221.5" r="8.5" fill="#172C76"/>
        <circle cx="224" cy="327.5" r="8.5" fill="#075572"/>
        <circle cx="362" cy="220" r="8.5" fill="url(#pearl)"/>
        <circle cx="224" cy="326" r="8.5" fill="url(#pearl)"/>
        <circle cx="359.3" cy="217" r="2.1" fill="#FFFFFF" opacity=".95"/>
        <circle cx="221.3" cy="323" r="2.1" fill="#FFFFFF" opacity=".95"/>
      </g>
    </g>
    <g filter="url(#pointer-shadow)">
      <path d="${polygonPath(POINTER)}" transform="translate(2.5 6.5)" fill="url(#pointer-side)" stroke="#A5B8F2" stroke-opacity=".18" stroke-width="1" stroke-linejoin="round"/>
      <path d="${polygonPath(POINTER)}" fill="url(#pointer)"/>
      <path d="${polygonPath(FACET)}" fill="url(#facet)"/>
      <path d="M244 230L303 314L336 380.4" stroke="url(#pointer-edge)" stroke-width="1.7" stroke-linejoin="round"/>
      <path d="${polygonPath(POINTER)}" stroke="url(#pointer-edge)" stroke-width="3" stroke-linejoin="round" clip-path="url(#pointer-clip)"/>
    </g>
  </g>
</svg>
`;
}

const clamp = (v) => Math.max(0, Math.min(1, v));
const mix = (a, b, t) => [
  a[0] + (b[0] - a[0]) * t,
  a[1] + (b[1] - a[1]) * t,
  a[2] + (b[2] - a[2]) * t,
];
const scale = (a, t) => [a[0] * t, a[1] * t, a[2] * t];
const add = (a, b, t) => [a[0] + b[0] * t, a[1] + b[1] * t, a[2] + b[2] * t];
const smooth = (a, b, x) => {
  const t = clamp((x - a) / (b - a));
  return t * t * (3 - 2 * t);
};
const gaussian = (x, width) => Math.exp(-(x * x) / (2 * width * width));
const softMask = (sd, blur) => 1 - smooth(-blur, blur, sd);
const normalize = (x, y, z) => {
  const d = Math.sqrt(x * x + y * y + z * z);
  return [x / d, y / d, z / d];
};
const LIGHT = normalize(-0.46, -0.58, 0.78);
const HALF = normalize(LIGHT[0], LIGHT[1], LIGHT[2] + 1);
const WHITE = [224, 244, 255];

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
const tileColor = linearGradient(68, 24, 424, 496, [
  [0, [25, 42, 66]],
  [0.5, [12, 23, 41]],
  [1, [5, 11, 24]],
]);
const signalColor = linearGradient(132, 132, 370, 222, [
  [0, [56, 189, 248]],
  [0.5, [14, 165, 233]],
  [1, [99, 102, 241]],
]);
const pointerColor = linearGradient(244, 230, 325, 394, [
  [0, [232, 253, 255]],
  [0.42, [203, 239, 254]],
  [1, [146, 193, 237]],
]);
const facetColor = linearGradient(262, 244, 354, 377, [
  [0, [185, 239, 255]],
  [0.5, [131, 201, 247]],
  [1, [126, 143, 224]],
]);

// Exact rounded-rectangle SDF with an analytic outward gradient.
function roundField(x, y, cx, cy, hx, hy, radius) {
  const px = x - cx;
  const py = y - cy;
  const qx = Math.abs(px) - hx + radius;
  const qy = Math.abs(py) - hy + radius;
  const ox = Math.max(qx, 0);
  const oy = Math.max(qy, 0);
  const length = Math.sqrt(ox * ox + oy * oy);
  const sd = length + Math.min(Math.max(qx, qy), 0) - radius;
  if (length > 0)
    return { sd, nx: (Math.sign(px) * ox) / length, ny: (Math.sign(py) * oy) / length };
  return qx > qy ? { sd, nx: Math.sign(px), ny: 0 } : { sd, nx: 0, ny: Math.sign(py) };
}
// Nearest points on the original centerline, including its three exact arcs.
// Using a true distance (rather than CSG unions) avoids normal seams at caps.
function frameField(x, y) {
  let dx = x - Math.max(176, Math.min(332, x));
  let dy = y - 150;
  let best = dx * dx + dy * dy;
  let gx = dx;
  let gy = dy;
  const consider = (px, py) => {
    const squared = px * px + py * py;
    if (squared < best) {
      best = squared;
      gx = px;
      gy = py;
    }
  };
  consider(x - 146, y - Math.max(180, Math.min(296, y)));
  consider(x - Math.max(176, Math.min(224, x)), y - 326);
  consider(x - 362, y - Math.max(180, Math.min(220, y)));
  for (const [cx, cy, sx, sy] of [
    [176, 180, -1, -1],
    [176, 296, -1, 1],
    [332, 180, 1, -1],
  ]) {
    dx = x - cx;
    dy = y - cy;
    if (dx * sx >= 0 && dy * sy >= 0) {
      const length = Math.hypot(dx, dy);
      if (length) consider(dx * (1 - 30 / length), dy * (1 - 30 / length));
    }
  }
  const d = Math.sqrt(best);
  return { sd: d - 18, nx: d ? gx / d : 0, ny: d ? gy / d : 0 };
}
const frameDistance = (x, y) => frameField(x, y).sd;
const segmentDistance = (x, y, ax, ay, bx, by) => {
  const ex = bx - ax;
  const ey = by - ay;
  const t = clamp(((x - ax) * ex + (y - ay) * ey) / (ex * ex + ey * ey));
  return Math.hypot(x - ax - ex * t, y - ay - ey * t);
};
function polygonField(x, y, polygon) {
  let inside = false;
  let minSquared = Infinity;
  let gx = 0;
  let gy = 0;
  for (let i = 0, j = polygon.length - 1; i < polygon.length; j = i++) {
    const [ax, ay] = polygon[j];
    const [bx, by] = polygon[i];
    const ex = bx - ax;
    const ey = by - ay;
    const t = clamp(((x - ax) * ex + (y - ay) * ey) / (ex * ex + ey * ey));
    const dx = x - ax - ex * t;
    const dy = y - ay - ey * t;
    const d2 = dx * dx + dy * dy;
    if (d2 < minSquared) {
      minSquared = d2;
      gx = dx;
      gy = dy;
    }
    if (ay > y !== by > y && x < ((bx - ax) * (y - ay)) / (by - ay) + ax) inside = !inside;
  }
  const distance = Math.sqrt(minSquared);
  const sign = inside ? -1 : 1;
  return {
    sd: distance * sign,
    nx: distance ? (gx * sign) / distance : 0,
    ny: distance ? (gy * sign) / distance : 0,
  };
}
function insidePolygon(x, y, polygon) {
  let inside = false;
  for (let i = 0, j = polygon.length - 1; i < polygon.length; j = i++) {
    const [ax, ay] = polygon[j];
    const [bx, by] = polygon[i];
    if (ay > y !== by > y && x < ((bx - ax) * (y - ay)) / (by - ay) + ax) inside = !inside;
  }
  return inside;
}

// Material response from a true surface normal, with a broad key and narrow
// dielectric reflection. Blue fill light keeps the lower bevel dimensional.
function illuminate(
  base,
  nx,
  ny,
  nz,
  { ambient = 0.35, diffuse = 0.65, specular = 0.3, gloss = 48 } = {},
) {
  const n = normalize(nx, ny, nz);
  const lambert = Math.max(0, n[0] * LIGHT[0] + n[1] * LIGHT[1] + n[2] * LIGHT[2]);
  const blinn = Math.max(0, n[0] * HALF[0] + n[1] * HALF[1] + n[2] * HALF[2]) ** gloss;
  let c = scale(base, ambient + diffuse * lambert);
  c = add(c, WHITE, specular * blinn);
  return add(c, [41, 64, 139], Math.max(0, n[0] * 0.4 + n[1] * 0.5) * 0.12);
}

function sample(x, y, fullBleed) {
  const tile = roundField(x, y, 256, 256, 236, 236, 112);
  if (!fullBleed && tile.sd > 0) return [0, 0, 0, 0];
  const inset = Math.max(0, -tile.sd);
  let color = tileColor(x, y);
  if (!fullBleed || inset > 0) {
    // Circular outer bevel rolls into a shallow, recessed satin dish.
    const t = clamp(inset / 15);
    const bevelSlope =
      inset < 15 ? (0.88 * (1 - t)) / Math.sqrt(Math.max(0.025, 1 - (1 - t) ** 2)) : 0;
    const dishSlope =
      inset > 15 && inset < 36 ? -0.22 * Math.sin(((inset - 15) / 21) * Math.PI) : 0;
    const slope = bevelSlope + dishSlope;
    color = illuminate(color, tile.nx * slope, tile.ny * slope, 1, {
      ambient: 0.64,
      diffuse: 0.43,
      specular: inset < 16 ? 0.34 : 0.025,
      gloss: inset < 16 ? 30 : 12,
    });
    const keyFacing = clamp(-tile.nx * 0.65 - tile.ny * 0.76);
    color = add(color, [139, 184, 209], gaussian(inset - 2.3, 0.85) * keyFacing * 0.55);
    color = scale(color, 1 - gaussian(inset - 18, 3.8) * 0.32);
    color = scale(color, 1 - gaussian(inset - 7, 5) * clamp(tile.nx * 0.5 + tile.ny * 0.8) * 0.6);
  }
  color = add(color, [12, 79, 109], gaussian(Math.hypot(x - 182, y - 190), 138) * 0.13);
  color = add(color, [55, 42, 135], gaussian(Math.hypot(x - 353, y - 275), 100) * 0.13);

  const frame = frameField(x, y);
  if (x > 82 && x < 428 && y > 88 && y < 397) {
    const shadow =
      0.45 * softMask(frameDistance(x - 6, y - 12), 17) +
      0.25 * softMask(frameDistance(x - 1, y - 4), 4);
    color = scale(color, 1 - Math.min(shadow, 0.78));
    const halo = gaussian(Math.max(0, frame.sd), 10) * 0.17;
    color = add(color, signalColor(x, y), halo);
  }
  const side = frameDistance(x - 1.5, y - 5);
  if (side <= 0) color = scale(signalColor(x, y), 0.27 + 0.08 * clamp((344 - y) / 212));
  if (frame.sd <= 0) {
    // h = sqrt(r² - d²): the signed-distance gradient gives exact cylindrical
    // normals, including the circular corners and hemispherical terminal caps.
    const radial = clamp((frame.sd + 18) / 18);
    const nz = Math.sqrt(Math.max(0, 1 - radial * radial));
    color = illuminate(signalColor(x, y), frame.nx * radial, frame.ny * radial, nz, {
      ambient: 0.3,
      diffuse: 0.69,
      specular: 0.66,
      gloss: 42,
    });
    const fresnel = (1 - nz) ** 3;
    color = add(color, [80, 136, 216], fresnel * 0.12);
  }
  // The mesh terminals sit on the tubing as tiny luminous glass pearls.
  for (const [cx, cy] of [
    [362, 220],
    [224, 326],
  ]) {
    const dx = x - cx;
    const dy = y - cy;
    const d = Math.hypot(dx, dy);
    if (d < 18) color = add(color, [80, 181, 255], gaussian(d, 7) * 0.22);
    if (d <= 8.5) {
      const nz = Math.sqrt(Math.max(0, 1 - (d / 8.5) ** 2));
      color = illuminate([168, 229, 255], dx / 8.5, dy / 8.5, nz, {
        ambient: 0.42,
        diffuse: 0.6,
        specular: 0.8,
        gloss: 60,
      });
      color = add(color, [32, 52, 124], (1 - nz) ** 3 * 0.25);
    }
  }

  if (x > 205 && x < 420 && y > 193 && y < 443) {
    // Two penumbras make the pointer visibly float, and are evaluated after
    // tubing/pearls so its shadow falls across those raised surfaces as well.
    const near = polygonField(x - 3, y - 7, POINTER).sd;
    const far = polygonField(x - 10, y - 19, POINTER).sd;
    color = scale(color, 1 - Math.min(0.83, 0.38 * softMask(near, 5) + 0.43 * softMask(far, 21)));
    const pointerSide = polygonField(x - 2.5, y - 6.5, POINTER);
    if (pointerSide.sd <= 0) {
      color = illuminate([77, 111, 177], pointerSide.nx, pointerSide.ny, 0.3, {
        ambient: 0.48,
        diffuse: 0.48,
        specular: 0.12,
        gloss: 36,
      });
    }
    const pointer = polygonField(x, y, POINTER);
    if (pointer.sd <= 0) {
      const right = insidePolygon(x, y, FACET);
      const bevel = 1 - smooth(0, 2.2, -pointer.sd);
      color = illuminate(
        right ? facetColor(x, y) : pointerColor(x, y),
        (right ? 0.3 : -0.12) + pointer.nx * bevel * 1.2,
        (right ? 0.06 : -0.08) + pointer.ny * bevel * 1.2,
        1,
        { ambient: 0.6, diffuse: 0.48, specular: 0.09, gloss: 45 },
      );
      // Crisp luminous spine between the two machined faces.
      const spine = Math.min(
        segmentDistance(x, y, 244, 230, 303, 314),
        segmentDistance(x, y, 303, 314, 336, 380.4),
      );
      if (Math.abs(spine) < 0.85 && right)
        color = mix(color, [236, 251, 255], 0.45 * (1 - Math.abs(spine) / 0.85));
    }
  }
  return [...color.map((c) => Math.min(255, Math.max(0, c))), 255];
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
