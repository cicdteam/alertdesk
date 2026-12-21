// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { APIRequestContext, Locator, Page } from '@playwright/test';

import { expect, runAlert, runAlerts, runApps, runFilter, test } from './stack';

// The crawler checks rules every page keeps, not scenarios: each control and
// link it finds on the page must keep them. It reads the markup the pages
// carry for it: data-count on a link that shows how many alerts (or rules)
// it leads to, data-key and data-rows on a feed group, aria-expanded on a
// group's toggle.

// name is what the page calls control c: the text of its label, else its own.
function name(c: Locator): Promise<string> {
  return c.evaluate((e) => {
    const label = e.closest('label');
    const own = label ? [...label.childNodes].filter((n) => n.nodeType === Node.TEXT_NODE) : [e];
    return own
      .map((n) => n.textContent)
      .join('')
      .trim();
  });
}

// press clicks c, a checkbox or a toggle button, and waits until it shows
// the click: a filter goes into the URL and the page renders the new URL in a
// transition, after the click returns.
async function press(c: Locator): Promise<void> {
  const pressed = () =>
    c.evaluate((e) => (e instanceof HTMLInputElement ? e.checked : e.getAttribute('aria-pressed') === 'true'));
  const was = await pressed();
  await c.click();
  await expect.poll(pressed).toBe(!was);
}

// feedShown waits until the feed shows an answer: its freshness line comes
// with the list, and a list of new filters starts without both.
function feedShown(page: Page): Promise<void> {
  return expect(page.locator('main .feed .freshness')).toBeVisible();
}

// feedState is the URL of the feed and the keys of its open groups, or null
// while the feed shows no answer.
function feedState(page: Page): Promise<{ url: string; open: string[] } | null> {
  return page.evaluate(() => {
    if (!document.querySelector('main .feed .freshness')) return null;
    const open = [...document.querySelectorAll('main li[data-key]')]
      .filter((li) => li.querySelector('[aria-expanded]')?.getAttribute('aria-expanded') === 'true')
      .map((li) => li.getAttribute('data-key') ?? '');
    return { url: location.pathname + location.search, open: open.sort() };
  });
}

// feedRows is the keys of the feed's groups, or null while the feed shows no
// answer. Without grouping a key is an alert id: every alert of the list,
// its group open or folded.
function feedRows(page: Page): Promise<string[] | null> {
  return page.evaluate(() =>
    document.querySelector('main .feed .freshness')
      ? [...document.querySelectorAll('main li[data-key]')].map((li) => li.getAttribute('data-key') ?? '').sort()
      : null,
  );
}

// change makes one change to the filter c, a checkbox or a select, and
// returns its undo. A select takes its first other option.
async function change(c: Locator): Promise<() => Promise<void>> {
  const select = async (v: string) => {
    await c.selectOption(v);
    await expect(c).toHaveValue(v);
  };
  const values = await c.evaluate((e) =>
    e instanceof HTMLSelectElement
      ? { was: e.value, to: [...e.options].find((o) => o.value !== e.value)?.value ?? '' }
      : null,
  );
  if (!values) {
    await press(c);
    return () => press(c);
  }
  await select(values.to);
  return () => select(values.was);
}

// repeats lists each line of 16 or more characters of a text block of main
// that another block holds too. The blocks are headings, paragraphs,
// captions and the description of the card.
function repeats(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const blocks = [
      ...document.querySelectorAll<HTMLElement>('main :is(h1, h2, h3, p, figcaption), main .findings > div:has(> .clamp)'),
    ];
    const lines = blocks.map((b) =>
      b.innerText
        .split('\n')
        .map((l) => l.trim())
        .filter((l) => l.length >= 16),
    );
    const found: string[] = [];
    blocks.forEach((a, i) =>
      blocks.forEach((b, j) => {
        if (i === j || a.contains(b) || b.contains(a)) return;
        for (const x of lines[i] ?? []) {
          for (const y of lines[j] ?? []) {
            if (y.includes(x)) found.push(`<${a.tagName}> "${x}" is in <${b.tagName}> "${y}"`);
          }
        }
      }),
    );
    return found;
  });
}

// unexplained lists the visible disabled buttons whose aria-describedby does
// not point to visible text.
function unexplained(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll<HTMLButtonElement>('button:disabled')]
      .filter((b) => b.checkVisibility({ visibilityProperty: true }))
      .filter((b) => {
        const ids = (b.getAttribute('aria-describedby') ?? '').split(/\s+/).filter(Boolean);
        const said = (id: string) => {
          const d = document.getElementById(id);
          return !!d && d.checkVisibility({ visibilityProperty: true }) && d.innerText.trim() !== '';
        };
        return ids.length === 0 || !ids.every(said);
      })
      .map((b) => b.innerText.trim() || b.outerHTML),
  );
}

// The card at path, loaded with its sections.
async function openCardAt(page: Page, path: string): Promise<void> {
  await page.goto(path);
  await expect(page.locator('main h1')).toBeVisible();
  await page.waitForLoadState('networkidle');
}

// crashPath is the path of the card of this run's first crash-looping pod.
async function crashPath(request: APIRequestContext): Promise<string> {
  return `/a/${(await runAlert(request, 'KubePodCrashLooping', `${runApps()[0]}-1`)).id}`;
}

// The card of this run's first crash-looping pod, loaded with its sections.
async function openCard(page: Page, request: APIRequestContext): Promise<void> {
  await openCardAt(page, await crashPath(request));
}

// shownRows is how many rows the page at href shows, once it shows them: the
// rules of the rules page (the broken rules banner leads there), else the
// alerts of the feed, every page of them.
async function shownRows(page: Page, href: string): Promise<number> {
  if (href.startsWith('/rules')) {
    await expect(page.locator('main .rules .freshness')).toBeVisible();
    return page.locator('main .rule-list > li').count();
  }
  await feedShown(page);
  const more = page.getByRole('button', { name: 'Load more resolved' });
  while (await more.isVisible()) {
    await more.click();
    await expect(more.and(page.locator(':disabled'))).toHaveCount(0);
  }
  return page
    .locator('main li[data-rows]')
    .evaluateAll((lis) => lis.reduce((s, li) => s + Number(li.getAttribute('data-rows')), 0));
}

// R1. Live alerts of the stack change the counts: the whole read, click and
// count is retried.
test('R1 count links lead to that many rows: dashboard', async ({ page }) => {
  await expect(async () => {
    await page.goto('/');
    const links = page.locator('main a[data-count]');
    await expect(links.first()).toBeVisible();
    const n = await links.count();
    for (let i = 0; i < n; i++) {
      if (i > 0) await page.goto('/');
      const link = links.nth(i);
      const count = Number(await link.getAttribute('data-count'));
      const href = await link.getAttribute('href');
      await link.click();
      expect(await shownRows(page, href ?? ''), `rows of ${href}`).toBe(count);
    }
  }).toPass({ timeout: 30_000 });
});

// The card at path with each closed section open: some counts are folded.
async function openCardUnfolded(page: Page, path: string): Promise<void> {
  await openCardAt(page, path);
  const closed = page.locator('main details:not([open]) > summary').filter({ visible: true });
  // Bounded: a section that does not open fails here, not at the test timeout.
  for (let i = 0; i < 20 && (await closed.count()) > 0; i++) await closed.first().click();
  await expect(closed).toHaveCount(0);
}

// crawlCard clicks each count link of the card at path, the card opened
// again for each, and counts the rows it leads to. As on the dashboard, the
// whole is retried.
async function crawlCard(page: Page, path: string): Promise<void> {
  await expect(async () => {
    await openCardUnfolded(page, path);
    const links = page.locator('main a[data-count]');
    await expect(links.first()).toBeVisible();
    const n = await links.count();
    for (let i = 0; i < n; i++) {
      if (i > 0) await openCardUnfolded(page, path);
      const link = links.nth(i);
      const count = Number(await link.getAttribute('data-count'));
      const href = await link.getAttribute('href');
      await link.click();
      expect(await shownRows(page, href ?? ''), `rows of ${href}`).toBe(count);
    }
  }).toPass({ timeout: 60_000 });
}

test('R1 count links lead to that many rows: card', async ({ page, request }) => {
  // Each link opens the card again: the retries need more than the default.
  test.setTimeout(90_000);
  await crawlCard(page, await crashPath(request));
});

// The second firing of E2ERefire from its chat link: the banner counts it
// with its first firing, its history the first firing alone.
test('R1 count links lead to that many rows: card from a chat link', async ({ page, request }) => {
  test.setTimeout(90_000);
  const refire = (await runAlerts(request)).find((a) => a.alertname === 'E2ERefire' && a.status === 'firing');
  if (!refire) throw new Error('no firing E2ERefire of this run');
  const path = `/f/${refire.source}/${refire.fingerprint}`;
  await openCardUnfolded(page, path);
  await expect(page).toHaveURL(new RegExp(`/a/${refire.id}\\?more=1&upto=[^&]+$`));
  const banner = page.locator('main .banner a');
  await expect(banner).toHaveText('all 2');
  await expect(banner).toHaveAttribute('data-count', '2');
  const history = page.getByRole('heading', { name: 'History of this alert' }).locator('..');
  await expect(history.locator('a[data-count]')).toHaveAttribute('data-count', '1');
  // The rest of the seed started 5 min after it, in its window.
  await expect(page.locator('main .nearby').getByRole('link', { name: / started in e2e / })).toHaveAttribute(
    'data-count',
    /^\d+$/,
  );
  await crawlCard(page, path);
});

// R2. A filter goes and comes back; a grouping goes to another mode and back
// (pressing the pressed mode changes nothing). Pause is no filter.
test('R2 toggling a filter twice restores the page: feed', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}`);
  await feedShown(page);
  const flood = page.locator('main li[data-key]').filter({ hasText: 'E2EFlood' }).filter({ hasText: runApps()[1] });
  const toggle = flood.locator('[aria-expanded]').first();
  if ((await toggle.getAttribute('aria-expanded')) !== 'true') await toggle.click();
  await expect(toggle).toHaveAttribute('aria-expanded', 'true');
  const before = await feedState(page);
  expect(before?.open.length).toBeGreaterThan(0);

  const filters = await page.locator('.filterbar input[type=checkbox]').all();
  for (const c of filters) {
    const what = await name(c);
    await press(c);
    await feedShown(page);
    await press(c);
    await expect.poll(() => feedState(page), { message: what }).toEqual(before);
  }

  const modes = page.locator('.grouping button[aria-pressed]');
  const mode = modes.and(page.locator('[aria-pressed=true]'));
  const back = page.locator('.grouping').getByRole('button', { name: await name(mode), exact: true });
  for (const c of await modes.all()) {
    if ((await c.getAttribute('aria-pressed')) === 'true') continue;
    const what = await name(c);
    await press(c);
    await feedShown(page);
    await press(back);
    await expect.poll(() => feedState(page), { message: what }).toEqual(before);
  }
});

// R3. Without grouping each alert is a group of its own: the group keys are
// every alert of the list.
test('R3 every filter changes the rows: feed', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}&group=none`);
  let all: string[] | null = null;
  await expect.poll(async () => (all = await feedRows(page))).not.toBeNull();

  const filters = await page.locator('.filterbar').locator('input[type=checkbox], select').all();
  expect(filters.length).toBeGreaterThan(0);
  for (const c of filters) {
    const what = await name(c);
    const undo = await change(c);
    // Until the feed shows an answer it counts as unchanged.
    await expect.poll(async () => (await feedRows(page)) ?? all, { message: what }).not.toEqual(all);
    await undo();
    await expect.poll(() => feedRows(page), { message: `${what} undone` }).toEqual(all);
  }
});

test('R4 a disabled button says why: feed', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}`);
  await feedShown(page);
  expect(await unexplained(page)).toEqual([]);
});

test('R4 a disabled button says why: card', async ({ page, request }) => {
  await openCard(page, request);
  expect(await unexplained(page)).toEqual([]);
});

test('R4 a disabled button says why: silence dialog', async ({ page, request }) => {
  await openCard(page, request);
  await page.getByRole('button', { name: 'Silence', exact: true }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByText(/^Matches \d+ active alerts?$/)).toBeVisible();
  // With an empty comment the silence cannot be created.
  await expect(dialog.getByRole('button', { name: 'Create silence' })).toBeDisabled();
  expect(await unexplained(page)).toEqual([]);
});

test('R5 no text repeats on the page: dashboard', async ({ page }) => {
  await page.goto('/');
  await expect(page.locator('main .freshness')).toBeVisible();
  expect(await repeats(page)).toEqual([]);
});

test('R5 no text repeats on the page: feed', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}`);
  await feedShown(page);
  expect(await repeats(page)).toEqual([]);
});

test('R5 no text repeats on the page: card', async ({ page, request }) => {
  await openCard(page, request);
  expect(await repeats(page)).toEqual([]);
});

test('R5 no text repeats on the page: silences', async ({ page }) => {
  await page.goto('/silences');
  await expect(page.locator('main .freshness')).toBeVisible();
  expect(await repeats(page)).toEqual([]);
});
