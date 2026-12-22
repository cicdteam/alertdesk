// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { Locator, Page } from '@playwright/test';

import { expect, runAlert, runApps, runFilter, test } from './stack';

// The tables between a phone and a wide screen: cards up to 900 px, then
// columns of fixed shares that line up from table to table.

const modes = ['app', 'alert', 'none'];

// overflowing lists the elements of locator whose content is wider than
// their box: it shows out of sight or over the next column.
function overflowing(locator: Locator): Promise<string[]> {
  return locator.evaluateAll((els) =>
    els
      .filter((e) => e.scrollWidth > e.clientWidth)
      .map((e) => `<${e.tagName} class="${e.className}"> ${e.scrollWidth} > ${e.clientWidth}: ${e.textContent}`),
  );
}

// fullyShown checks that cell shows from its left to its right edge in the
// window of width: nothing of it is out of sight to the right.
async function fullyShown(cell: Locator, width: number, what: string): Promise<void> {
  await expect(cell, what).toBeVisible();
  const box = await cell.boundingBox();
  expect(box?.x, what).toBeGreaterThanOrEqual(0);
  expect((box?.x ?? 0) + (box?.width ?? Infinity), what).toBeLessThanOrEqual(width);
}

test('tables are cards up to 900 px', async ({ page }) => {
  const width = 700;
  await page.setViewportSize({ width, height: 900 });
  const [a] = runApps();
  await page.goto('/');
  const panel = page.locator('main .firing-now');
  const row = panel.locator('tr').filter({ has: page.getByRole('link', { name: `shop/${a}`, exact: true }) });
  await expect(row).toBeVisible();
  const heads = panel.locator('table.firing thead');
  await expect(heads).not.toHaveCount(0);
  for (const head of await heads.all()) {
    const box = await head.boundingBox();
    expect(box?.width).toBeLessThanOrEqual(1);
    expect(box?.height).toBeLessThanOrEqual(1);
  }
  expect(await overflowing(panel.locator('.scroll'))).toEqual([]);
  await fullyShown(row.locator('td.hint'), width, 'dashboard');

  for (const mode of modes) {
    await page.goto(`/alerts?${runFilter()}&group=${mode}`);
    const err = page
      .locator('main .groups tbody tr')
      .filter({ has: page.getByRole('link', { name: 'HighErrorRate', exact: true }) });
    await expect(err, mode).toBeVisible();
    expect(await overflowing(page.locator('main .groups .scroll')), mode).toEqual([]);
    await fullyShown(err.locator('td.hint'), width, mode);
  }
});

// lefts is the left edge of each cell of the first row of each table of
// tables, one list per table.
function lefts(tables: Locator): Promise<number[][]> {
  return tables.evaluateAll((ts) =>
    ts.map((t) => [...(t.querySelector('tbody tr')?.children ?? [])].map((c) => c.getBoundingClientRect().left)),
  );
}

// sameLefts checks that the rows of ls, the left edges of their cells, are
// least or more and start each column at the same left edge.
function sameLefts(ls: number[][], least: number, what: string): void {
  expect(ls.length, what).toBeGreaterThanOrEqual(least);
  const [first = []] = ls;
  for (const l of ls) {
    expect(l.length, what).toBe(first.length);
    l.forEach((x, i) => expect(Math.abs(x - (first[i] ?? NaN)), `${what}: column ${i + 1}`).toBeLessThanOrEqual(1));
  }
}

// lineUp checks that the tables of tables are two or more (at least) and
// start each column at the same left edge, and that no cell of them
// overflows.
async function lineUp(tables: Locator, least: number, what: string): Promise<void> {
  sameLefts(await lefts(tables), least, what);
  expect(await overflowing(tables.locator('tbody :is(th, td)')), what).toEqual([]);
}

test('columns line up from table to table', async ({ page }) => {
  for (const width of [901, 1280]) {
    await page.setViewportSize({ width, height: 900 });
    for (const mode of ['app', 'alert']) {
      await page.goto(`/alerts?${runFilter()}&group=${mode}`);
      const tables = page.locator('main .groups table');
      await expect(tables.first()).toBeVisible();
      await lineUp(tables, 2, `${mode} at ${width}`);
    }
    await page.goto('/');
    const tables = page.locator('main table.firing');
    await expect(tables.first()).toBeVisible();
    await lineUp(tables, 1, `dashboard at ${width}`);
  }
});

// Made-up silences: the seed has none over 30 days, so no second table.
test('the two tables of the silences line up, their conditions open', async ({ page }) => {
  const day = 86_400_000;
  const item = (id: number, days: number, value: string) => ({
    source: 'e2e',
    cluster: 'e2e',
    id: `00000000-0000-4000-8000-00000000000${id}`,
    matchers: ['alertname', 'namespace', 'pod', 'job'].map((name) => ({
      name,
      value: `${name}-${value}`,
      is_regex: false,
      is_equal: true,
    })),
    starts_at: new Date(Date.now() - day).toISOString(),
    ends_at: new Date(Date.now() + days * day).toISOString(),
    created_by: 'very.long.login.of.a.person@example.com',
    comment: value,
    state: 'active',
    rule_disabled: days > 30,
  });
  const silences = [item(1, 1, 'short'), item(2, 2, 'x'.repeat(300)), item(3, 400, 'long-'.repeat(40))];
  await page.route(
    (url) => url.pathname === '/api/v1/silences',
    (route) => route.fulfill({ json: { silences, errors: [] } }),
  );
  for (const width of [375, 901, 1280]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto('/silences');
    const conditions = page.locator('main summary');
    await expect(conditions).toHaveCount(3);
    for (const c of await conditions.all()) await c.click();
    const tables = page.locator('main table');
    if (width > 900) await lineUp(tables, 2, `silences at ${width}`);
    else expect(await overflowing(tables.locator('tbody :is(th, td)')), `silences at ${width}`).toEqual([]);
    expect(await page.evaluate(() => document.documentElement.scrollWidth), `at ${width}`).toBeLessThanOrEqual(width);
  }
});

// The lists of the card, its history and what else started nearby, opened:
// the last of the three E2EResolved has the other two as its history, and
// the rest of the seed started around it.
async function cardLists(page: Page, id: number): Promise<Locator> {
  await page.goto(`/a/${id}`);
  await page.locator('main .nearby summary').click();
  const lists = page.locator('main ul.rows');
  await expect(lists).toHaveCount(2);
  return lists;
}

test('the lists of the card line up in columns', async ({ page, request }) => {
  const { id } = await runAlert(request, 'E2EResolved', `${runApps()[0]}-r-info`);
  for (const width of [901, 1280]) {
    await page.setViewportSize({ width, height: 900 });
    const lists = await cardLists(page, id);
    for (const [i, list] of (await lists.all()).entries()) {
      const rows = list.locator('.row');
      const ls = await rows.evaluateAll((rs) =>
        rs.map((r) => [...r.children].map((c) => c.getBoundingClientRect().left)),
      );
      sameLefts(ls, 2, `list ${i + 1} at ${width}`);
      expect(await overflowing(rows.locator(':scope > *')), `list ${i + 1} at ${width}`).toEqual([]);
    }
  }
  // A phone: the rows wrap, the page keeps its width.
  const phone = 375;
  await page.setViewportSize({ width: phone, height: 812 });
  await cardLists(page, id);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(phone);
});

// broken lists the words of the object cells of page, spaces apart, that
// fit their cell yet wrap onto two lines.
function broken(page: Page): Promise<string[]> {
  return page.locator('main .groups tbody tr > :nth-child(4)').evaluateAll((cells) =>
    cells.flatMap((cell) => {
      const s = getComputedStyle(cell);
      const room = cell.clientWidth - parseFloat(s.paddingLeft) - parseFloat(s.paddingRight);
      const found: string[] = [];
      const walk = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
      for (let n = walk.nextNode(); n; n = walk.nextNode()) {
        const text = n.textContent ?? '';
        for (const m of text.matchAll(/\S+/g)) {
          // The width of the word on one line, in the font of its text.
          const probe = document.createElement('span');
          probe.style.cssText = 'position: absolute; visibility: hidden; white-space: pre';
          probe.textContent = m[0];
          n.parentElement?.append(probe);
          const wide = probe.getBoundingClientRect().width;
          probe.remove();
          if (wide >= room) continue;
          const r = document.createRange();
          r.setStart(n, m.index);
          r.setEnd(n, m.index + m[0].length);
          const tops = [...r.getClientRects()].map((x) => x.top);
          if (tops.some((top) => Math.abs(top - (tops[0] ?? top)) >= 1)) found.push(`${m[0]} in ${room} px`);
        }
      }
      return found;
    }),
  );
}

test('no name breaks inside when it fits', async ({ page }) => {
  for (const width of [901, 1024, 1280, 1600]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(`/alerts?${runFilter()}&group=none`);
    await expect(page.locator('main .groups tbody tr').first()).toBeVisible();
    expect(await broken(page), `at ${width}`).toEqual([]);
  }
});

// The time and the duration of a firing row are never cut in two, and stand
// side by side where the table has room.
test('a firing row keeps its time and its duration whole', async ({ page }) => {
  for (const width of [375, 901, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto('/');
    const cells = page.locator('main table.firing tbody .since').filter({ visible: true });
    await expect(cells.first()).toBeVisible();
    const parts = await cells.evaluateAll((els) =>
      els.map((e) => [...e.children].map((c) => ({ lines: c.getClientRects().length, top: c.getBoundingClientRect().top }))),
    );
    for (const [time, duration] of parts) {
      expect([time?.lines, duration?.lines], `at ${width}`).toEqual([1, 1]);
      if (width === 1440) expect(duration?.top, `at ${width}`).toBe(time?.top);
    }
  }
});
