// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Checks the build output against the server's CSP (script-src 'self',
// fonts from default-src 'self'): no inline script, no inline event handler,
// the bundle is in assets/, the fonts are woff2 files there and not data:
// URLs.
// Usage: node scripts/check-dist.mjs [dist-dir]

import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { argv } from 'node:process';

const dir = argv[2] ?? 'dist';
const html = readFileSync(join(dir, 'index.html'), 'utf8');

if (/<script\b(?![^>]*\ssrc=)[^>]*>/i.test(html)) {
  throw new Error(`${dir}/index.html has a <script> without src`);
}
if (/\son[a-z]+\s*=/i.test(html)) {
  throw new Error(`${dir}/index.html has an inline event handler`);
}
const assets = readdirSync(join(dir, 'assets'));
if (assets.length === 0) {
  throw new Error(`${dir}/assets is empty`);
}
if (!assets.some((f) => f.endsWith('.woff2'))) {
  throw new Error(`${dir}/assets has no .woff2 font`);
}
// Every browser alertdesk supports reads woff2: a .woff is dead weight.
const other = assets.find((f) => /\.(woff|ttf|otf|eot)$/.test(f));
if (other) {
  throw new Error(`${dir}/assets/${other} is a font in another format than woff2`);
}
for (const f of assets.filter((f) => f.endsWith('.css'))) {
  if (readFileSync(join(dir, 'assets', f), 'utf8').includes('data:font')) {
    throw new Error(`${dir}/assets/${f} inlines a font as a data: URL`);
  }
}
