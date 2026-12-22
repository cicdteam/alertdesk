// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { API, LOGIN, PASSWORD, SIGNED_OUT, expect, runAlert, runApps, runFilter, test } from './stack';

test('every page loads without errors', async ({ page, request }) => {
  const err = await runAlert(request, 'HighErrorRate');
  // Wait for what each page shows once its data is in (Freshness shows after
  // the first answer), then for the late requests (the card's sections), so
  // the guard sees all of them.
  const pages = [
    ['/', page.getByRole('heading', { name: 'Firing now' })],
    [`/alerts?${runFilter()}`, page.locator('main').getByText(runApps()[0]).first()],
    [`/a/${err.id}`, page.locator('main h1')],
    ['/silences', page.locator('main .freshness')],
    ['/rules', page.locator('main .freshness')],
  ] as const;
  for (const [path, ready] of pages) {
    await page.goto(path);
    await expect(ready, path).toBeVisible();
    await page.waitForLoadState('networkidle');
  }
});

// The rules page is out of the navigation: the dashboard's broken rules
// banner and the card lead there.
test('the navigation links the three pages', async ({ page }) => {
  await page.goto('/');
  for (const [name, href] of [
    ['Dashboard', '/'],
    ['Alerts', '/alerts'],
    ['Silences', '/silences'],
  ] as const) {
    await expect(page.getByRole('link', { name, exact: true })).toHaveAttribute('href', href);
  }
});

test('the keyboard skips the menu and the filters', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}`);
  const group = page.locator('main .group').first();
  await expect(group).toBeVisible();
  // Shown only while it has the focus.
  const skip = page.getByRole('link', { name: 'Skip to the content' });
  expect((await skip.boundingBox())?.height).toBeLessThanOrEqual(1);
  await page.keyboard.press('Tab');
  await expect(skip).toBeFocused();
  expect((await skip.boundingBox())?.height).toBeGreaterThan(16);
  await page.keyboard.press('Enter');
  await page.keyboard.press('Tab');
  await expect(page.getByRole('link', { name: 'Skip to the alerts' })).toBeFocused();
  await page.keyboard.press('Enter');
  await page.keyboard.press('Tab');
  await expect(group.getByRole('button').first()).toBeFocused();
  await expect(page).toHaveURL(`${API}/alerts?${runFilter()}`);
});

test('an unknown path says so', async ({ page }) => {
  await page.goto('/nope');
  await expect(page.getByRole('heading', { name: 'Page not found' })).toBeVisible();
});

test.describe('signed out', () => {
  test.use({ storageState: SIGNED_OUT });

  test('login returns to the page asked for and logout ends the session', async ({ page }) => {
    await page.goto('/alerts');
    await expect(page).toHaveURL(`${API}/login?next=%2Falerts`);
    // No wrong password here: 5 failures in 15 minutes lock the login out
    // (the Vitest tests cover the error).
    await page.getByLabel('Login').fill(LOGIN);
    await page.getByLabel('Password').fill(PASSWORD);
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page).toHaveURL(`${API}/alerts`);
    await expect(page.getByText('On-call Engineer')).toBeVisible();

    await page.getByRole('button', { name: 'Log out' }).click();
    await expect(page).toHaveURL(/\/login/);
    await page.goto('/alerts');
    await expect(page).toHaveURL(`${API}/login?next=%2Falerts`);
  });
});
