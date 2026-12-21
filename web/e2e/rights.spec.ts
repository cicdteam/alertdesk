// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { BrowserContext } from '@playwright/test';

import { AM, API, SIGNED_OUT, VIEWER_LOGIN, VIEWER_PASSWORD, expect, runAlert, runID, test } from './stack';

// viewer may log in but not silence: in groups, not in silence_groups
// (deploy/dev/alertdesk-e2e.yaml). It logs in once, in a browser context of
// its own, on API, the tests' alertdesk (setup.ts makes sure it is not the
// demo's); every test here runs with that session instead of oncall's.
let viewer: Awaited<ReturnType<BrowserContext['storageState']>>;

test.beforeAll(async ({ browser }) => {
  const context = await browser.newContext({ storageState: SIGNED_OUT });
  try {
    const login = await context.request.post(`${API}/api/v1/auth/login`, {
      data: { login: VIEWER_LOGIN, password: VIEWER_PASSWORD },
    });
    if (login.status() !== 200) throw new Error(`login as ${VIEWER_LOGIN}: ${login.status()} ${await login.text()}`);
    viewer = await context.storageState();
  } finally {
    await context.close();
  }
});

// Playwright reads a fixture's dependencies from the pattern; it has none.
// eslint-disable-next-line no-empty-pattern
test.use({ storageState: async ({}, use) => use(viewer) });

test('the card of a silenced alert offers a viewer no silence action', async ({ page, request }) => {
  const silenced = await runAlert(request, 'E2ESilenced');
  await page.goto(`/a/${silenced.id}`);
  // The card's head renders this line and its actions at once: once the
  // line shows, a Silence, Extend or Remove button would show too.
  await expect(page.locator('main').getByText(/^silenced by e2e until /)).toBeVisible();
  for (const name of ['Silence', 'Extend', 'Remove']) {
    await expect(page.getByRole('button', { name, exact: true }), name).toHaveCount(0);
  }
});

test('the silences page offers a viewer no remove', async ({ page }) => {
  await page.goto('/silences');
  await expect(page.locator('li.silence').filter({ hasText: `Seed of ${runID()}` })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Remove', exact: true })).toHaveCount(0);
});

// A valid request, so only the right can refuse it. Its matchers match no
// alert and it would last a minute: harmless should the right ever fail.
test('the server refuses a silence from a viewer', async ({ request }) => {
  const comment = `e2e viewer ${runID()}`;
  const matcher = (name: string, value: string) => ({ name, value, is_regex: false, is_equal: true });
  const res = await request.post(`${API}/api/v1/silences`, {
    data: {
      source: 'e2e',
      matchers: [matcher('e2e_run', runID()), matcher('alertname', 'E2ENoSuchAlert')],
      duration: '1m',
      comment,
      confirmed: true,
    },
  });
  expect(res.status()).toBe(403);
  expect(await res.json()).toEqual({ error: 'silence_forbidden' });
  const silences = (await (await request.get(`${AM}/api/v2/silences`)).json()) as { comment: string }[];
  expect(silences.filter((s) => s.comment === comment)).toEqual([]);
});

test('auth/me tells a viewer they may not silence', async ({ request }) => {
  const res = await request.get(`${API}/api/v1/auth/me`);
  expect(res.status()).toBe(200);
  expect(await res.json()).toMatchObject({ login: VIEWER_LOGIN, can_silence: false });
});
