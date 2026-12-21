// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { defineConfig } from '@playwright/test';

import { API } from './e2e/stack';

// Runs against the dev stack (make dev-up): one stack, so one worker.
export default defineConfig({
  testDir: 'e2e',
  globalSetup: './e2e/setup.ts',
  workers: 1,
  fullyParallel: false,
  retries: 0,
  reporter: 'list',
  use: {
    baseURL: API,
    locale: 'en-US',
    colorScheme: 'light',
    viewport: { width: 1280, height: 900 },
  },
  projects: [
    { name: 'chromium', use: { browserName: 'chromium' } },
    // Safari's engine keeps a Secure cookie only over https: the login over
    // the stand's http is its check. It runs in the Playwright image, which
    // has WebKit's libraries (make e2e-webkit).
    { name: 'webkit', use: { browserName: 'webkit' }, grep: /signed out/ },
  ],
});
