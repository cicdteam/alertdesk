// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import react from '@vitejs/plugin-react';
import { defineConfig } from 'vitest/config';

export default defineConfig({
  plugins: [react()],
  build: {
    outDir: 'dist',
    // No data: URLs: the CSP default-src 'self' blocks inlined fonts.
    assetsInlineLimit: 0,
    sourcemap: false,
  },
  // Dev only: the dev stack's alertdesk (make dev-up), with its LDAP login.
  server: { proxy: { '/api': 'http://127.0.0.1:8080' } },
  // A fixed time zone keeps formatted times the same on every machine.
  test: {
    include: ['src/**/*.test.{ts,tsx}'],
    environment: 'jsdom',
    setupFiles: ['src/test/setup.ts'],
    env: { TZ: 'UTC' },
  },
});
