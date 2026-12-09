#!/usr/bin/env node
/**
 * Generates the TailAssist PWA suite with the canonical desktop artwork.
 * Uses only local code and Node built-ins; all edges use 4×4 supersampling.
 *
 * Usage: node scripts/gen-pwa-icons.mjs [outDir]
 *        (defaults to apps/web/public)
 */
import { mkdirSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { renderPng, renderSvg } from './gen-desktop-icons.mjs';

const outDir = resolve(process.argv[2] ?? 'apps/web/public');
mkdirSync(outDir, { recursive: true });

// Maskable PWA and Apple icons require opaque corners. The complete emblem
// remains inside the central 80% safe circle, including its pointer's tail.
for (const [name, size] of [
  ['icon-192.png', 192],
  ['icon-512.png', 512],
  ['apple-touch-icon.png', 180],
]) {
  const file = resolve(outDir, name);
  writeFileSync(file, renderPng(size, { fullBleed: true }));
  process.stdout.write(`wrote ${file} (${size}×${size})\n`);
}

// The scalable favicon retains the desktop tile's silhouette.
writeFileSync(resolve(outDir, 'icon.svg'), renderSvg());
process.stdout.write(`wrote ${resolve(outDir, 'icon.svg')}\n`);
