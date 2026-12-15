#!/usr/bin/env node
/**
 * Generate the PWA and website icons. A custom output directory writes the
 * entire suite there without touching either application.
 * Usage: node scripts/gen-pwa-icons.mjs [outDir]
 */
import { mkdirSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { renderPng, renderSvg } from './gen-desktop-icons.mjs';

const outDir = resolve(process.argv[2] ?? 'apps/web/public');
const dirs = process.argv[2] ? [outDir] : [outDir, resolve('apps/site/public')];
const touch = renderPng(180, { fullBleed: true });
for (const dir of dirs) {
  mkdirSync(dir, { recursive: true });
  writeFileSync(resolve(dir, 'icon.svg'), renderSvg());
  writeFileSync(resolve(dir, 'favicon.svg'), renderSvg({ compact: true }));
  writeFileSync(resolve(dir, 'apple-touch-icon.png'), touch);
  process.stdout.write(`wrote browser icons into ${dir}\n`);
}

for (const size of [192, 512]) {
  writeFileSync(resolve(outDir, `icon-${size}.png`), renderPng(size, { fullBleed: true }));
}
