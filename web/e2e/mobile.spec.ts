// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { Page } from '@playwright/test';

import { expect, runAlert, runApps, runFilter, test } from './stack';

const width = 375;

test.use({
  viewport: { width, height: 812 },
  isMobile: true,
  hasTouch: true,
  colorScheme: 'dark',
  locale: 'ru-RU',
});

test('no page scrolls sideways', async ({ page, request }) => {
  const err = await runAlert(request, 'HighErrorRate');
  // Wait for what each page shows once its data is in, then for the late
  // requests, so the width is measured on the full page.
  const pages = [
    ['/', page.locator('main h2').first()],
    [`/alerts?${runFilter()}`, page.getByLabel('Статус')],
    [`/a/${err.id}`, page.locator('main h1')],
    ['/silences', page.locator('main .freshness')],
    ['/rules', page.locator('main .freshness')],
  ] as const;
  for (const [path, ready] of pages) {
    await page.goto(path);
    await expect(ready, path).toBeAttached();
    await page.waitForLoadState('networkidle');
    expect(await page.evaluate(() => document.documentElement.scrollWidth), path).toBeLessThanOrEqual(width);
  }
});

test('the firing tables are cards on a phone', async ({ page }) => {
  const [, , c, d] = runApps();
  await page.goto('/');
  const panel = page.locator('main .firing-now');
  // The row of 60 characters and 20 long alertnames is in.
  await expect(panel.getByRole('rowheader', { name: `shop/${d}`, exact: true })).toBeVisible();
  // The headers are gone from the screen, not from screen readers.
  const heads = panel.locator('table.firing thead');
  await expect(heads).not.toHaveCount(0);
  for (const head of await heads.all()) {
    const box = await head.boundingBox();
    expect(box?.width).toBeLessThanOrEqual(1);
    expect(box?.height).toBeLessThanOrEqual(1);
  }
  await expect(panel.getByRole('columnheader', { name: 'Объект' }).first()).toBeAttached();
  await expect(panel.getByRole('button', { name: `Заглушить E2ESingle у shop/${c}`, exact: true })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);
});

// Each feed row is a card in every grouping: nothing out of sight to the
// right of its box and no blank height under what it shows.
test('the feed rows are cards on a phone', async ({ page }) => {
  for (const mode of ['app', 'alert', 'none']) {
    await page.goto(`/alerts?${runFilter()}&group=${mode}`);
    await expect(page.locator('main .groups tbody tr').first(), mode).toBeVisible();
    const boxes = await page.locator('main .groups .scroll').evaluateAll((els) =>
      els.map((e) => [e.scrollWidth, e.clientWidth]),
    );
    for (const [scroll, client] of boxes) expect(scroll, mode).toBeLessThanOrEqual(client ?? 0);
    // blank is the height under the lowest content of a row, its padding aside.
    const blank = await page.locator('main .groups tbody tr').evaluateAll((trs) =>
      trs.map((tr) => {
        const bottom = Math.max(
          ...[...tr.children].map((c) => {
            const r = document.createRange();
            r.selectNodeContents(c);
            return r.getBoundingClientRect().bottom;
          }),
        );
        return tr.getBoundingClientRect().bottom - parseFloat(getComputedStyle(tr).paddingBottom) - bottom;
      }),
    );
    for (const b of blank) expect(b, mode).toBeLessThanOrEqual(1);
    expect(await page.evaluate(() => document.documentElement.scrollWidth), mode).toBeLessThanOrEqual(width);
  }
});

// twoLines checks the header of page at width w: the menu of 40 px targets
// in one line, the controls in another, nothing sideways.
async function twoLines(page: Page, w: number) {
  const links = page.locator('header nav a');
  await expect(links).toHaveCount(3);
  const boxes = await Promise.all((await links.all()).map((a) => a.boundingBox()));
  for (const box of boxes) {
    expect(box?.height).toBeGreaterThanOrEqual(40);
    expect(box?.y).toBe(boxes[0]?.y);
  }
  expect((await page.locator('header').boundingBox())?.height).toBeLessThanOrEqual(96);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(w);
}

// Two lines: the menu, then the user and short buttons; on the narrowest
// phones too, in the longer English words as well.
for (const w of [width, 320]) {
  test(`the header is the menu in one line and the controls in another at ${w} px`, async ({ page }) => {
    await page.setViewportSize({ width: w, height: 812 });
    await page.goto('/');
    await twoLines(page, w);
    await expect(page.getByRole('button', { name: 'Светлая тема' })).toHaveText('', { useInnerText: true });
    const english = page.getByRole('button', { name: 'English' });
    await expect(english).toHaveText('EN', { useInnerText: true });
    await english.click();
    await expect(page.getByRole('button', { name: 'Русский' })).toHaveText('RU', { useInnerText: true });
    await twoLines(page, w);
  });
}

test('the filters open in a drawer', async ({ page }) => {
  await page.goto('/alerts');
  const status = page.getByLabel('Статус');
  await expect(status).not.toBeInViewport();
  await page.getByRole('button', { name: 'Фильтры' }).click();
  await expect(status).toBeInViewport();
});

// With the drawer closed the chips show every filter, those of the controls
// in the drawer too; on a wide screen the controls show their own.
test('the active filters show as chips with the drawer closed', async ({ page }) => {
  const [a] = runApps();
  await page.goto(`/alerts?cluster=e2e&app=${a}&status=firing&severity=critical&label.namespace=shop`);
  const toggle = page.getByRole('button', { name: 'Фильтры (4)', exact: true });
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');
  const chip = (text: string) => page.locator('main .chips .chip').filter({ hasText: text });
  for (const text of ['cluster=e2e', `app=shop/${a}`, 'status=firing', 'severity=critical']) {
    await expect(chip(text), text).toBeVisible();
  }
  await page.waitForLoadState('networkidle');
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width);

  await page.setViewportSize({ width: 1280, height: 812 });
  await expect(chip(`app=shop/${a}`)).toBeVisible();
  await expect(chip('cluster=e2e')).toBeHidden();
  await expect(page.getByLabel('Кластер')).toHaveValue('e2e');
});

test('the silence dialog fills the screen', async ({ page, request }) => {
  const err = await runAlert(request, 'HighErrorRate');
  await page.goto(`/a/${err.id}`);
  await page.getByRole('button', { name: 'Заглушить', exact: true }).click();
  const box = await page.locator('dialog[open]').boundingBox();
  expect(box?.x).toBe(0);
  expect(box?.width).toBe(width);
});
