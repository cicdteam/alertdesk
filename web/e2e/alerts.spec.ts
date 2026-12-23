// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { expect, runAlert, runApps, runFilter, test } from './stack';

const hostilePod = '<img src=x onerror=alert(1)>';

test('the dashboard leads to the feed and the card', async ({ page, request }) => {
  const err = await runAlert(request, 'HighErrorRate');
  const [app] = runApps();
  await page.goto('/');
  await page.locator(`main a[href*="app=${app}&"]`).first().click();
  await expect(page).toHaveURL(new RegExp(`/alerts\\?.*app=${app}(&|$)`));
  const main = page.locator('main');
  await expect(main.getByText('KubePodCrashLooping').first()).toBeVisible();
  await expect(main.getByText('HighErrorRate').first()).toBeVisible();
  await main.locator('tbody tr', { hasText: hostilePod }).getByRole('link', { name: 'HighErrorRate' }).click();
  await expect(page).toHaveURL(new RegExp(`/a/${err.id}(\\?|$)`));
});

test('a filter change goes into the URL', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}`);
  const row = page.locator('main tbody tr', { hasText: hostilePod });
  await expect(row).toBeVisible();
  await page.getByLabel('Status').selectOption('resolved');
  await expect(page).toHaveURL(/[?&]status=resolved(&|$)/);
  await expect(row).toHaveCount(0);
});

test('Back from a card returns to the place in the feed', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}&group=none`);
  const link = page.locator('main .groups a[href^="/a/"]').last();
  await link.scrollIntoViewIfNeeded();
  const y = await page.evaluate(() => window.scrollY);
  expect(y).toBeGreaterThan(200);
  await link.click();
  await expect(page.locator('main h1')).toBeVisible();
  await page.goBack();
  await expect(link).toBeInViewport();
  expect(await page.evaluate(() => window.scrollY)).toBe(y);
});

test('the card renders hostile text as text', async ({ page, request }) => {
  const err = await runAlert(request, 'HighErrorRate');
  await page.goto(`/a/${err.id}`);
  const main = page.locator('main');
  // The labels sit in a closed details: present as text is what counts.
  await expect(main.locator('.labels li').filter({ hasText: `pod=${hostilePod}` })).toBeAttached();
  await expect(main.getByText('<script>alert(1)</script> see', { exact: false })).toBeVisible();
  // The links come with the context, the late sections after it.
  await page.waitForLoadState('networkidle');
  // The server drops the javascript: runbook: neither a link nor its text.
  await expect(main.getByText('Runbook', { exact: true })).toHaveCount(0);
  await expect(main.locator('img')).toHaveCount(0);
  await expect(main.locator('script')).toHaveCount(0);
  const external = (await main.locator('a').evaluateAll((as) => as.map((a) => a.getAttribute('href') ?? ''))).filter(
    (h) => !h.startsWith('/'),
  );
  expect(external).toContain('https://wiki.example.com/r');
  for (const h of external) expect(h).toMatch(/^https?:\/\//);
});

test('a chat link opens the card', async ({ page, request }) => {
  const err = await runAlert(request, 'HighErrorRate');
  const at = Math.floor(Date.parse(err.starts_at) / 1000);
  await page.goto(`/f/${err.source}/${err.fingerprint}?at=${at}`);
  await expect(page).toHaveURL(new RegExp(`/a/${err.id}(\\?|$)`));
});
