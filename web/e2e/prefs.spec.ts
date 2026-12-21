// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { expect, test } from './stack';

test.describe('a light system', () => {
  test.use({ colorScheme: 'light' });

  test('the theme is dark for a new browser, then the stored choice', async ({ page }) => {
    await page.goto('/');
    const html = page.locator('html');
    await expect(html).toHaveAttribute('data-theme', 'dark');
    await page.getByRole('button', { name: 'Light theme' }).click();
    await expect(html).toHaveAttribute('data-theme', 'light');
    await page.reload();
    await expect(html).toHaveAttribute('data-theme', 'light');
    await page.getByRole('button', { name: 'Dark theme' }).click();
    await expect(html).toHaveAttribute('data-theme', 'dark');
  });
});

test.describe('a Russian browser', () => {
  test.use({ locale: 'ru-RU' });

  test('the language follows the browser, then the stored choice', async ({ page }) => {
    await page.goto('/');
    await expect(page.getByRole('link', { name: 'Дашборд', exact: true })).toBeVisible();
    await page.getByRole('button', { name: 'English' }).click();
    await expect(page.getByRole('link', { name: 'Dashboard', exact: true })).toBeVisible();
    await expect(page.locator('html')).toHaveAttribute('lang', 'en');
    await page.reload();
    await expect(page.getByRole('link', { name: 'Dashboard', exact: true })).toBeVisible();
  });
});
