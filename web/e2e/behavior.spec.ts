// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { APIRequestContext, Locator, Page } from '@playwright/test';

import { API, expect, runAlert, runApps, runFilter, runID, test } from './stack';

// The rows of the behavior table of the UI fixes design, one test each, in
// the Russian the table is written in.
test.use({ locale: 'ru-RU' });

// shown waits until the feed shows an answer: its freshness line comes with
// the list.
function shown(page: Page): Promise<void> {
  return expect(page.locator('main .feed .freshness')).toBeVisible();
}

// groupOf is the feed group titled title.
function groupOf(page: Page, title: string): Locator {
  const head = page.locator('.group h2').getByText(title, { exact: true });
  return page.locator('main li[data-key]').filter({ has: head });
}

// rowOf is the feed row of the alert named alertname, its link to the card:
// without grouping a row stands alone, under no group header.
function rowOf(page: Page, alertname: string): Locator {
  return page.locator('main .groups tbody tr').filter({ has: page.getByRole('link', { name: alertname, exact: true }) });
}

// app is the title of this run's app i of runApps() in the feed: the seed's
// namespace, then the app.
const app = (i: number) => `shop/${runApps()[i]}`;

// silence is the Silence of a card; a group's names its group, a row's its alert.
const silence = { name: 'Заглушить', exact: true };
const groupSilence = (title: string) => ({ name: `Заглушить ${title}`, exact: true });
const rowSilence = { name: /^Заглушить / };

// openCard opens the card of this run's first crash-looping pod.
async function openCard(page: Page, id: number): Promise<void> {
  await page.goto(`/a/${id}`);
  await expect(page.locator('main h1')).toBeVisible();
}

const crashID = async (request: APIRequestContext) =>
  (await runAlert(request, 'KubePodCrashLooping', `${runApps()[0]}-1`)).id;

test('feed: a filter change keeps an opened group open', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}&status=resolved`);
  await shown(page);
  // E2EResolved x3: resolved only, closed until opened.
  const toggle = groupOf(page, app(0)).locator('.group [aria-expanded]');
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');
  await toggle.click();
  await expect(toggle).toHaveAttribute('aria-expanded', 'true');

  // The group of E2EOldResolved alone, folded as any resolved group.
  const old = groupOf(page, app(1));
  await expect(old).toHaveCount(1);
  await page.getByLabel('Период').selectOption('1h');
  // The new list is in once the alert that started 3 h ago is gone.
  await expect(old).toHaveCount(0);
  await expect(toggle).toHaveAttribute('aria-expanded', 'true');
});

test('feed: silenced alerts are hidden, counted and shown on request', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}&group=none`);
  await shown(page);
  const silenced = rowOf(page, 'E2ESilenced');
  await expect(silenced).toHaveCount(0);
  await expect(page.getByLabel('показывать заглушённые')).not.toBeChecked();

  await page.getByRole('button', { name: '+1 заглушено' }).click();
  await expect(page).toHaveURL(/[?&]silenced=include(&|$)/);
  await expect(page.getByLabel('показывать заглушённые')).toBeChecked();
  await expect(silenced).toContainText('заглушён');
  await expect(page.getByRole('button', { name: '+1 заглушено' })).toHaveCount(0);
});

test('feed: "show inhibited" shows the inhibited alert', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}&group=none`);
  await shown(page);
  const target = rowOf(page, 'E2EInhibitTarget');
  await expect(target).toHaveCount(0);
  // The check goes through the URL, after the click: check() would look too early.
  const inhibited = page.getByLabel('показывать подавленные inhibit-правилом');
  await inhibited.click();
  await expect(inhibited).toBeChecked();
  await expect(target).toContainText('подавлен');
});

// preset clicks button and checks that the silence dialog opens on preset name.
async function preset(page: Page, button: Locator, name: string): Promise<void> {
  const dialog = page.getByRole('dialog');
  await button.click();
  await expect(dialog.getByRole('radio', { name })).toBeChecked();
  await dialog.getByRole('button', { name: 'Отмена' }).click();
  await expect(dialog).toHaveCount(0);
}

test('feed: every grouping offers a silence on each firing row, none on a group of several alerts', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}`);
  await shown(page);
  const main = page.locator('main');
  // rowSilences waits until every firing row, and no resolved one, has its
  // Silence button.
  const rowSilences = async () => {
    const firing = main.locator('.groups tbody tr').filter({ has: page.locator('.status').getByText('firing', { exact: true }) });
    const rows = await firing.count();
    expect(rows).toBeGreaterThan(0);
    await expect(main.locator('.groups tbody').getByRole('button', rowSilence)).toHaveCount(rows);
  };

  const group = groupOf(page, app(0));
  await expect(group.locator('.group')).toContainText('KubePodCrashLooping x2');
  await expect(group.locator('.group')).toContainText('HighErrorRate');
  await rowSilences();
  // The app preset matches one alertname: the rows silence the rest.
  await expect(group.locator('.group').getByRole('button', groupSilence(app(0)))).toHaveCount(0);
  const crash = group.getByRole('button', { name: `Заглушить KubePodCrashLooping ${runApps()[0]}-1`, exact: true });
  await preset(page, crash, 'только этот алерт');

  for (const [mode, group] of [
    ['Алерт', 'alert'],
    ['Без группировки', 'none'],
  ]) {
    await page.locator('.grouping').getByRole('button', { name: mode, exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`[?&]group=${group}(&|$)`));
    await expect(main.locator('.group').getByRole('button', rowSilence)).toHaveCount(0);
    await rowSilences();
    // Without grouping no header repeats a row.
    if (group === 'none') await expect(main.locator('.group')).toHaveCount(0);
  }
});

test('feed: an app group of one alert offers the app silence on the group', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}&alertname=KubePodCrashLooping`);
  await shown(page);
  const group = groupOf(page, app(0));
  await expect(group.locator('.group')).toContainText('KubePodCrashLooping x2');
  await preset(page, group.locator('.group').getByRole('button', groupSilence(app(0))), 'этот алерт у приложения');
});

test('feed: a group of 7 rows shows 5 and the rest on "ещё 2"', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}&group=alert`);
  await shown(page);
  const flood = groupOf(page, 'E2EFlood');
  await expect(flood).toHaveAttribute('data-rows', '7');
  await expect(flood.locator('.group [aria-expanded]')).toHaveAttribute('aria-expanded', 'true');
  await expect(flood.locator('tbody tr')).toHaveCount(5);
  await flood.getByRole('button', { name: 'ещё 2', exact: true }).click();
  await expect(flood.locator('tbody tr')).toHaveCount(7);
});

test('feed: an old group=rule_app link opens grouped by app', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}&group=rule_app`);
  await shown(page);
  await expect(page.locator('.grouping').getByRole('button', { name: 'Приложение', exact: true })).toHaveAttribute(
    'aria-pressed',
    'true',
  );
  await expect(groupOf(page, app(0))).toHaveCount(1);
});

test('feed: the period of 1 h leaves out what started 3 h ago, firing or resolved, 24 h shows it', async ({ page }) => {
  await page.goto(`/alerts?${runFilter()}&group=none`);
  await shown(page);
  const firing = rowOf(page, 'E2EOld');
  const resolved = rowOf(page, 'E2EOldResolved');
  await expect(firing).toHaveCount(1);
  await expect(resolved).toHaveCount(1);
  // Only the new list asks for a start: the old one is off the page by then.
  const asked = page.waitForRequest((r) => r.url().includes('started_from='));
  await page.getByLabel('Период').selectOption('1h');
  await asked;
  // The new list is in, not a page without one.
  await expect(rowOf(page, 'E2ESingle')).toHaveCount(1);
  await expect(firing).toHaveCount(0);
  await expect(resolved).toHaveCount(0);
  await page.getByLabel('Период').selectOption('24h');
  await expect(firing).toHaveCount(1);
  await expect(resolved).toHaveCount(1);
});

test('feed: "Ссылка" copies only a URL, and it opens the same list', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  await page.goto(`/alerts?${runFilter()}&group=none`);
  await shown(page);
  const hrefs = () =>
    page.locator('main .groups a[href^="/a/"]').evaluateAll((as) => as.map((a) => a.getAttribute('href')).sort());
  const before = await hrefs();
  expect(before.length).toBeGreaterThan(0);

  await page.getByRole('button', { name: 'Ссылка', exact: true }).click();
  await expect(page.getByText('Скопировано')).toBeVisible();
  const url = await page.evaluate(() => navigator.clipboard.readText());
  expect(url.startsWith(`${API}/alerts?`), url).toBe(true);
  expect(url).not.toMatch(/\s/);

  await page.goto(url);
  await shown(page);
  await expect.poll(hrefs).toEqual(before);
});

test('silence: an empty comment keeps the button off and says "Нужен комментарий"', async ({ page, request }) => {
  await openCard(page, await crashID(request));
  await page.locator('main .top').getByRole('button', silence).click();
  const dialog = page.getByRole('dialog');
  const create = dialog.getByRole('button', { name: 'Создать заглушение' });
  await expect(create).toBeDisabled();
  await expect(create).toHaveAccessibleDescription('Нужен комментарий');
  await expect(dialog.getByText('Нужен комментарий', { exact: true })).toBeVisible();

  await dialog.getByLabel('Комментарий (обязательно)').fill('e2e');
  await expect(create).toBeEnabled();
  await expect(dialog.getByText('Нужен комментарий', { exact: true })).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Отмена' }).click();
  await expect(dialog).toHaveCount(0);
});

test('card: the summary is not repeated under the links', async ({ page, request }) => {
  await openCard(page, await crashID(request));
  // The seed's summary, in the title alone (the rows of other alerts below
  // carry their own).
  const top = page.locator('main .top');
  await expect(top.locator('h1')).toContainText('Pod is crash looping');
  await expect(top.getByText('Pod is crash looping')).toHaveCount(1);
});

test('card: a link to other clusters only when they had alerts', async ({ page, request }) => {
  const id = await crashID(request);
  // The other cluster is the demo's dev, whose alerts start at their own
  // pace: the count is the one the card itself got.
  const ctx = page.waitForResponse((r) => r.url().endsWith(`/api/v1/alerts/${id}/context`));
  await openCard(page, id);
  const n = ((await (await ctx).json()) as { other_clusters: unknown[] }).other_clusters.length;
  // Folded at the bottom of the card: opened, it shows its links.
  await expect(page.getByRole('heading', { name: /^Что ещё началось в это время \(±15 мин\): \d+$/ })).toBeVisible();
  await page.locator('main .nearby summary').click();
  const windowLink = page.locator('main').getByRole('link', { name: /^(все )?\d+ алерт(а|ов)?, начавш(ий|ие)ся в / });
  await expect(windowLink).toBeVisible();
  const others = page.locator('main .nearby').getByText('в других кластерах:');
  if (n === 0) await expect(others).toHaveCount(0);
  else await expect(others.getByRole('link')).toHaveCount(n);
});

test('card: the findings come before the graph, what else fired last and folded', async ({ page, request }) => {
  await openCard(page, await crashID(request));
  const card = page.locator('main .card');
  await expect(card.locator('.findings h2')).toHaveText('Вывод');
  const titles = await card.locator('h2').allInnerTexts();
  expect(titles.indexOf('Вывод')).toBe(0);
  expect(titles.indexOf('График')).toBeGreaterThan(0);
  const last = card.locator(':scope > :last-child');
  await expect(last.locator(':scope > h2')).toHaveText(/^Что ещё началось в это время/);
  await expect(last.locator(':scope > details')).not.toHaveAttribute('open');
});

test('card: "Ссылка" copies only the URL of the card, and it opens the card', async ({ page, context, request }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  const id = await crashID(request);
  await openCard(page, id);
  const title = await page.locator('main h1').innerText();

  await page.locator('main .top').getByRole('button', { name: 'Ссылка', exact: true }).click();
  await expect(page.getByText('Скопировано')).toBeVisible();
  const url = await page.evaluate(() => navigator.clipboard.readText());
  expect(url).toBe(`${API}/a/${id}`);

  await page.goto(url);
  await expect(page.locator('main h1')).toHaveText(title);
});

test('dashboard: the critical bucket of the resolved opens that many resolved critical alerts', async ({ page }) => {
  // Live alerts of the stack resolve too: the whole read, click and count is retried.
  await expect(async () => {
    await page.goto('/');
    const bucket = page.locator('main a[data-count]').filter({ hasText: /^\d+ critical$/ });
    const count = Number(await bucket.getAttribute('data-count'));
    await bucket.click();
    await expect(page).toHaveURL(/\/alerts\?status=resolved&severity=critical&from=[^&]+$/);
    await shown(page);
    const more = page.getByRole('button', { name: 'Загрузить ещё закрытые' });
    while (await more.isVisible()) {
      await more.click();
      await expect(more.and(page.locator(':disabled'))).toHaveCount(0);
    }
    const rows = await page
      .locator('main li[data-rows]')
      .evaluateAll((lis) => lis.reduce((s, li) => s + Number(li.getAttribute('data-rows')), 0));
    expect(rows).toBe(count);
    await expect(page.locator('main .group > [class*="sev-"]:not(.sev-critical)')).toHaveCount(0);
  }).toPass({ timeout: 30_000 });
});

test('dashboard: the broken rules banner leads to the broken rule', async ({ page }) => {
  // Right after the stack starts, vmalert evaluates the rule within 15 s and
  // alertdesk reads it within 15 s more: the dashboard shows it on a later poll.
  test.setTimeout(90_000);
  await page.goto('/');
  // vmalert-e2e's one rule, which fails at every evaluation (deploy/dev/rules-e2e.yml).
  const banner = page.getByRole('link', { name: '1 правило с ошибкой', exact: true });
  await expect(banner).toBeVisible({ timeout: 60_000 });
  await banner.click();
  await expect(page).toHaveURL(/\/rules\?broken=1$/);
  await expect(page.locator('main .rule-list > li b')).toHaveText(['E2EBrokenRule']);
});

// firingRow is the row of object in "Горит сейчас" on the dashboard.
function firingRow(page: Page, object: string): Locator {
  return page
    .locator('main table.firing tbody tr')
    .filter({ has: page.getByRole('rowheader', { name: object, exact: true }) });
}

test('dashboard: a firing app leads to its feed, an alertname of it adds its filter', async ({ page }) => {
  // The seed's namespace: an app is its name in its namespace.
  const a = `shop/${runApps()[0]}`;
  const app = `cluster=e2e&app=${runApps()[0]}`;
  await page.goto('/');
  await firingRow(page, a).getByRole('link', { name: a, exact: true }).click();
  await expect(page).toHaveURL(new RegExp(`/alerts\\?${app}&status=firing&label\\.namespace=shop$`));
  await shown(page);
  await page.goBack();
  await firingRow(page, a).getByRole('link', { name: 'HighErrorRate', exact: true }).click();
  await expect(page).toHaveURL(
    new RegExp(`/alerts\\?${app}&alertname=HighErrorRate&status=firing&label\\.namespace=shop$`),
  );
  await shown(page);
});

test('dashboard: Silence on a firing row of one alertname, none on a row of several', async ({ page }) => {
  const [a, , c] = runApps();
  const shop = (app: string) => `shop/${app}`;
  await page.goto('/');
  await expect(firingRow(page, shop(a))).toContainText('KubePodCrashLooping x2, HighErrorRate');
  await expect(firingRow(page, shop(a)).getByRole('button')).toHaveCount(0);
  const single = firingRow(page, shop(c)).getByRole('button', {
    name: `Заглушить E2ESingle у ${shop(c)}`,
    exact: true,
  });
  await preset(page, single, 'этот алерт у приложения');
});

test('dashboard: the refresh of a tile polls its cluster, off while it runs, and loads again', async ({ page }) => {
  // The answer is held after it came, so that the button is seen off while
  // the request runs. The instance keeps its webhook: the new alert a re-poll
  // brings is the Go test's (TestClusterRefresh).
  let status = 0;
  let release = () => {};
  const held = new Promise<void>((r) => (release = r));
  await page.route('**/api/v1/clusters/e2e/refresh', async (route) => {
    const response = await route.fetch();
    status = response.status();
    await held;
    await route.fulfill({ response });
  });
  await page.goto('/');
  const refresh = page.getByRole('button', { name: 'Обновить e2e', exact: true });
  await refresh.click();
  await expect(refresh).toBeDisabled();
  const reloaded = page.waitForResponse((r) => r.request().method() === 'GET' && r.url().endsWith('/api/v1/dashboard'));
  release();
  await expect(refresh).toBeEnabled();
  expect(status).toBe(204);
  expect((await reloaded).status()).toBe(200);
  await expect(page.getByRole('alert')).toHaveCount(0);
});

test('chat link: a group link without label. opens the one matching card', async ({ page, request }) => {
  const single = await runAlert(request, 'E2ESingle');
  await page.goto(`/f/${single.source}?alertname=E2ESingle&e2e_run=${runID()}`);
  await expect(page).toHaveURL(new RegExp(`/a/${single.id}$`));
  await expect(page.locator('main h1')).toBeVisible();
});

test('menu: no "Правила", "Заглушено" for the silences', async ({ page }) => {
  await page.goto('/');
  await expect(page.locator('header nav a')).toHaveText(['Дашборд', 'Алерты', 'Заглушено']);
});

// The clusters are those of the config, not only those with silences: here the
// list is emptied, the instance has dev and e2e.
test('silences: every cluster of the instance has a button, even with no silences', async ({ page }) => {
  await page.route(
    (url) => url.pathname === '/api/v1/silences',
    (route) => route.fulfill({ json: { silences: [], errors: [] } }),
  );
  await page.goto('/silences');
  await expect(page.getByText('Активных заглушений нет')).toBeVisible();
  const clusters = page.getByRole('group', { name: 'Кластер' }).getByRole('button');
  await expect(clusters).toHaveText(['Все кластеры 0', 'dev 0', 'e2e 0']);
  await clusters.last().click();
  await expect(page).toHaveURL(/\/silences\?cluster=e2e$/);
});
