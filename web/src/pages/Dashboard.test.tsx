// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import type { Dashboard } from '../api/types';
import { App } from '../App';
import { initI18n } from '../i18n';
import { makeAlert } from '../test/alert';
import { cannotSilence, fetchStub, json, signedIn, type Routes } from '../test/fetchStub';

const fixture: Dashboard = {
  now: '2026-12-18T15:00:00Z',
  clusters: [
    {
      name: 'prod-1',
      state: 'firing',
      counts: { warning: 5, '?': 1, critical: 3 },
      silenced: 2, inhibited: 0,
      burst: {
        since: '2026-12-18T01:05:00Z',
        until: '2026-12-18T01:40:00Z',
        count: 4,
        first_id: 42,
        first_title: 'Pod is **crash looping**',
        first_app: 'checkout',
        first_namespace: 'shop',
        first_node: 'node-3',
      },
    },
    {
      name: 'prod-2',
      state: 'no_data',
      since: '2026-12-18T02:14:00Z',
      reason: 'x509: certificate has expired',
      // Stale: the API counts the stored firing rows whatever the state.
      counts: { critical: 2 },
      silenced: 1, inhibited: 0,
    },
    { name: 'prod-3', state: 'ok', counts: {}, silenced: 0, inhibited: 0 },
    // Webhooks still come: the counts stand, the missing Watchdog is the warning.
    { name: 'prod-4', state: 'no_heartbeat', since: '2026-12-18T14:30:00Z', counts: { warning: 2 }, silenced: 0, inhibited: 0 },
  ],
  apps: [
    {
      cluster: 'prod-1',
      namespace: 'shop',
      app: 'checkout',
      alertnames: [
        { name: 'KubePodCrashLooping', count: 2 },
        { name: 'HighHTTP5xxRate', count: 1 },
      ],
      severity: 'critical',
      since: '2026-12-18T13:50:00Z',
      alert_id: 7,
      hint: { pods: 2, restarts: 4, reasons: { OOMKilled: 4 } },
      count: 3,
    },
  ],
  infra: [
    {
      cluster: 'prod-1',
      node: 'worker-1',
      alertnames: [{ name: 'NodeNetworkDown', count: 1 }],
      severity: 'critical',
      since: '2026-12-18T14:10:00Z',
      alert_id: 8,
      count: 1,
    },
    {
      cluster: 'prod-2',
      nodes: 3,
      alertnames: [{ name: 'NodeClockSkew', count: 3 }],
      severity: 'warning',
      since: '2026-12-18T14:20:00Z',
      alert_id: 9,
      count: 3,
    },
    // Neither app nor node: the cluster itself.
    {
      cluster: 'prod-1',
      alertnames: [{ name: 'KubeAPIDown', count: 1 }],
      severity: 'critical',
      since: '2026-12-18T14:40:00Z',
      alert_id: 10,
      count: 1,
    },
  ],
  chronic: [
    {
      cluster: 'prod-1',
      app: 'batch',
      alertnames: [{ name: 'JobFailed', count: 2 }],
      severity: 'warning',
      since: '2026-12-16T10:00:00Z',
      alert_id: 3,
      count: 2,
    },
  ],
  resolved_12h: { warning: 17, critical: 4 },
  noisy_24h: [
    { cluster: 'prod-1', app: 'checkout', alertname: '', count: 14 },
    { cluster: 'prod-1', app: '', alertname: 'NodeClockSkew', count: 9 },
  ],
  broken_rules: 0,
  broken_rule_sources: [],
  truncated: false,
};

// tick moves the fake clock and lets the answered fetches settle.
async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

// load renders the dashboard page with answer for GET /api/v1/dashboard and
// routes for the other requests.
async function load(answer: () => Response | Promise<Response>, routes: Routes = {}) {
  fetchStub({ ...signedIn, 'GET /api/v1/dashboard': answer, ...routes });
  const r = render(
    <MemoryRouter initialEntries={['/']}>
      <App />
    </MemoryRouter>,
  );
  await tick(0);
  return r;
}

const href = (el: Element | null) => el?.closest('a')?.getAttribute('href');
const clusterRow = (name: string) => screen.getByRole('link', { name }).closest('li');
// The firing counts of a tile, each a link to its alerts in the feed.
const countBadge = 'a[data-count] [class*="sev-"]';
const counts = (tile: Element | null) =>
  [...(tile?.querySelectorAll<HTMLAnchorElement>('.line a[data-count]') ?? [])].map((a) => [
    a.textContent,
    a.getAttribute('href'),
    a.dataset.count,
  ]);
const bar = (tile: Element | null) => tile?.querySelector('.tile-bar')?.className;

beforeEach(async () => {
  await initI18n('en');
  vi.useFakeTimers({
    now: new Date(fixture.now),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('Dashboard shows no_data', async () => {
  await load(() => json(200, fixture));

  const prod2 = clusterRow('prod-2');
  expect(prod2?.textContent).toContain('no data since 02:14: x509: certificate has expired');
  expect(prod2?.textContent).not.toMatch(/\bok\b/);
  expect(prod2?.querySelectorAll(countBadge).length).toBe(0);
  expect(prod2?.textContent).not.toContain('silenced');

  const prod1 = clusterRow('prod-1');
  expect([...(prod1?.querySelectorAll(countBadge) ?? [])].map((b) => b.textContent)).toEqual([
    'critical 3',
    'warning 5',
    '? 1',
  ]);
  expect(prod1?.textContent).toContain('silenced 2');
  expect(prod1?.textContent).not.toMatch(/\bok\b/);

  expect(clusterRow('prod-3')?.textContent).toBe('prod-30 alerts');
});

test('Dashboard shows on each tile heard from the number of its firing alerts in the color of the worst', async () => {
  await load(() => json(200, fixture));
  const total = (name: string) => {
    const el = clusterRow(name)?.querySelector('.total');
    return el && [el.textContent, el.className];
  };
  expect(total('prod-1')).toEqual(['9 alerts', 'total worst-critical']);
  expect(total('prod-2')).toBe(null);
  expect(total('prod-3')).toEqual(['0 alerts', 'total none']);
  expect(total('prod-4')).toEqual(['2 alerts', 'total worst-warning']);
});

test('Dashboard says that nothing fires, and of which clusters it knows', async () => {
  const quiet = { ...fixture, apps: [], infra: [], chronic: [] };
  const ok = fixture.clusters.filter((c) => c.state === 'ok');
  await load(() => json(200, { ...quiet, clusters: ok }));
  expect(screen.getByText('Nothing is firing.')).toBeTruthy();
  cleanup();

  // A cluster not heard from may well be on fire.
  const deaf = fixture.clusters.filter((c) => c.state === 'no_data');
  await load(() => json(200, { ...quiet, clusters: [...ok, ...deaf] }));
  expect(screen.queryByText('Nothing is firing.')).toBe(null);
  expect(screen.getByText('Nothing is firing in the clusters that are heard from.')).toBeTruthy();
  cleanup();

  await load(() => json(200, fixture));
  expect(screen.queryByText(/^Nothing is firing/)).toBe(null);
});

test('Dashboard shows no_heartbeat with the counts', async () => {
  await load(() => json(200, fixture));
  const prod4 = clusterRow('prod-4');
  expect(prod4?.textContent).toContain('no heartbeat since 14:30');
  expect([...(prod4?.querySelectorAll(countBadge) ?? [])].map((b) => b.textContent)).toEqual(['warning 2']);
});

test('Dashboard shows each cluster as a tile with a bar of its worst firing severity', async () => {
  const { container } = await load(() => json(200, fixture));
  expect([...container.querySelectorAll('.tile')].map((tile) => tile.querySelector('a')?.textContent)).toEqual([
    'prod-1',
    'prod-2',
    'prod-3',
    'prod-4',
  ]);
  expect(href(screen.getByRole('link', { name: 'prod-3' }))).toBe('/alerts?cluster=prod-3&status=firing');
  expect(bar(clusterRow('prod-1'))).toBe('tile-bar sev-critical');
  expect(bar(clusterRow('prod-2'))).toBe('tile-bar state-gray');
  expect(bar(clusterRow('prod-3'))).toBe('tile-bar state-ok');
  // The counts stand, but the cluster is not heard from.
  expect(bar(clusterRow('prod-4'))).toBe('tile-bar state-gray');
});

test('Dashboard tile bar takes the unknown severity when only it fires', async () => {
  await load(() =>
    json(200, { ...fixture, clusters: [{ name: 'prod-1', state: 'firing', counts: { '?': 2 }, silenced: 0, inhibited: 0 }] }),
  );
  expect(bar(clusterRow('prod-1'))).toBe('tile-bar sev-unknown');
});

test('Dashboard links each firing count of a tile to its alerts in the feed', async () => {
  await load(() => json(200, fixture));
  const prod1 = clusterRow('prod-1');
  expect(counts(prod1)).toEqual([
    ['critical 3', '/alerts?cluster=prod-1&status=firing&severity=critical', '3'],
    ['warning 5', '/alerts?cluster=prod-1&status=firing&severity=warning', '5'],
    ['? 1', '/alerts?cluster=prod-1&status=firing&severity=%3F', '1'],
  ]);
  // The feed shows the silenced alerts among the others: more rows than the
  // count says, so the link carries no data-count.
  const silenced = screen.getByText('silenced 2');
  expect(silenced.closest('li')).toBe(prod1);
  expect(href(silenced)).toBe('/alerts?cluster=prod-1&status=firing&silenced=include');
  expect(silenced.closest('a')?.dataset.count).toBe(undefined);
  expect(counts(clusterRow('prod-3'))).toEqual([]);
});

test('Dashboard tile without heartbeat shows its state and a long reason without counts', async () => {
  const reason = 'watchdog '.repeat(34).slice(0, 300);
  await load(() =>
    json(200, {
      ...fixture,
      clusters: [
        { name: 'prod-4', state: 'no_heartbeat', since: '2026-12-18T14:30:00Z', reason, counts: {}, silenced: 0, inhibited: 0 },
      ],
    }),
  );
  const prod4 = clusterRow('prod-4');
  expect(reason.length).toBe(300);
  expect(prod4?.textContent).toContain(`no heartbeat since 14:30: ${reason}`);
  expect(bar(prod4)).toBe('tile-bar state-gray');
  expect(counts(prod4)).toEqual([]);
  expect(prod4?.textContent).not.toMatch(/\bok\b/);
});

test('Dashboard links the tiles, the burst and the noisy rows to the feed', async () => {
  await load(() => json(200, fixture));

  expect(href(screen.getByRole('link', { name: 'prod-1' }))).toBe('/alerts?cluster=prod-1&status=firing');

  expect(clusterRow('prod-1')?.textContent).toContain(
    'Latest wave: 4 alerts since 01:05First: shop/checkout: Pod is crash looping',
  );
  expect(href(screen.getByRole('link', { name: 'shop/checkout: Pod is crash looping' }))).toBe('/a/42');
  expect(href(screen.getByRole('link', { name: /^\d+ alerts since / }))).toBe(
    '/alerts?cluster=prod-1&status=firing&started_from=2026-12-18T01%3A05%3A00Z&started_to=2026-12-18T01%3A40%3A00Z',
  );

  // 24 h is the feed's default range.
  expect(href(screen.getByRole('link', { name: 'checkout 14' }))).toBe('/alerts?cluster=prod-1&app=checkout');
  expect(href(screen.getByRole('link', { name: 'NodeClockSkew 9' }))).toBe(
    '/alerts?cluster=prod-1&alertname=NodeClockSkew',
  );
});

// The window is the burst's alerts alone, its bounds the API's times as
// they are: Postgres keeps microseconds, a rounded bound would miss a row.
test('Dashboard links the burst to the firing alerts that started in it, with their count', async () => {
  const burst = {
    since: '2026-12-18T14:12:00.123456Z',
    until: '2026-12-18T14:20:00.5Z',
    count: 2,
    first_id: 42,
    first_title: 'Node is not ready',
    first_node: 'node-3',
  };
  const clusters = fixture.clusters.map((c) => (c.name === 'prod-1' ? { ...c, burst } : c));
  await load(() => json(200, { ...fixture, clusters }));
  expect(href(screen.getByRole('link', { name: 'node-3: Node is not ready' }))).toBe('/a/42');
  const link = screen.getByRole('link', { name: /^\d+ alerts since / });
  expect(link.dataset.count).toBe('2');
  expect(href(link)).toBe(
    '/alerts?cluster=prod-1&status=firing&started_from=2026-12-18T14%3A12%3A00.123456Z&started_to=2026-12-18T14%3A20%3A00.5Z',
  );
});

test('Dashboard links each resolved severity to its feed with its count', async () => {
  await load(() => json(200, { ...fixture, resolved_12h: { warning: 17, '?': 2, critical: 4 } }));
  const line = screen.getByRole('link', { name: '4 critical' }).closest('p');
  expect(line?.textContent).toBe('Resolved in 12\u00a0h: 4 critical, 17 warning, 2 ?');
  expect(
    [...(line?.querySelectorAll('a') ?? [])].map((a) => [a.textContent, a.getAttribute('href'), a.dataset.count]),
  ).toEqual([
    ['4 critical', '/alerts?status=resolved&severity=critical&range=12h', '4'],
    ['17 warning', '/alerts?status=resolved&severity=warning&range=12h', '17'],
    ['2 ?', '/alerts?status=resolved&severity=%3F&range=12h', '2'],
  ]);
});

test('Dashboard words the tiles in sentence case', async () => {
  await initI18n('ru');
  await load(() => json(200, fixture));
  expect(clusterRow('prod-2')?.textContent).toBe('prod-2нет данных с 02:14: x509: certificate has expired');
  expect(clusterRow('prod-4')?.textContent).toBe('prod-42 алертаwarning 2нет heartbeat с 14:30');
  expect(screen.getByText('заглушено 2').closest('li')).toBe(clusterRow('prod-1'));
});

test('Dashboard reports the broken rules on top and each unreadable rule source in its cluster tile or else on top', async () => {
  await initI18n('ru');
  const { container } = await load(() =>
    json(200, {
      ...fixture,
      clusters: [...fixture.clusters, { name: 'dev', state: 'ok', counts: {}, silenced: 0, inhibited: 0 }],
      broken_rules: 2,
      broken_rule_sources: [
        {
          cluster: 'dev',
          origin: 0,
          url: 'http://vmalert:8880',
          last_ok_at: '2026-12-18T14:10:00Z',
          last_error_at: '2026-12-18T14:59:00Z',
          last_error: 'dial tcp: i/o timeout',
        },
        // Never read, and no longer in the config: no address.
        { cluster: 'dev', origin: 1, last_error_at: '2026-12-18T14:59:00Z', last_error: 'connection refused' },
        // The cluster has no tile: it keeps a banner.
        { cluster: 'gone', origin: 0, last_error: 'connection refused' },
      ],
    }),
  );
  const rules = screen.getByRole('link', { name: '2 правила с ошибками' });
  expect(href(rules)).toBe('/rules?broken=1');
  expect(rules.dataset.count).toBe('2');
  expect(rules.closest('.banner')).toBeTruthy();

  const dev = clusterRow('dev');
  // The tile names the cluster already; the address is a hover away.
  const since = screen.getByRole('link', { name: 'правила не читаются с 14:10' });
  expect(since.title).toBe('http://vmalert:8880');
  expect(href(since)).toBe('/rules?cluster=dev');
  expect(since.closest('li')).toBe(dev);
  // Not a count of alerts or rules.
  expect(since.dataset.count).toBe(undefined);
  const never = screen.getByRole('link', { name: 'правила не читаются, ошибка в 14:59' });
  expect(href(never)).toBe('/rules?cluster=dev');
  expect(never.closest('li')).toBe(dev);
  const gone = screen.getByRole('link', { name: 'Правила кластера gone не читаются' });
  expect(href(gone)).toBe('/rules?cluster=gone');
  expect(gone.closest('li')).toBe(null);
  // The sources of the tiles moved from the banners into the tiles.
  expect([...container.querySelectorAll('.banner')].map((b) => b.textContent)).toEqual([
    '2 правила с ошибками',
    'Правила кластера gone не читаются',
  ]);
});

test('Dashboard freshness line says when the data came, not how the Alertmanagers answer', async () => {
  await initI18n('ru');
  const { container } = await load(() => json(200, fixture));
  const freshness = container.querySelector('main .freshness')?.textContent;
  expect(freshness).toMatch(/^обновлено /);
  expect(freshness).not.toContain('Alertmanager');
});

test('Dashboard calls the noisy line what it counts: the starts', async () => {
  await load(() => json(200, fixture));
  expect(screen.getByRole('link', { name: 'checkout 14' }).closest('p')?.textContent).toBe(
    'Most often started in 24\u00a0h: checkout 14, NodeClockSkew 9',
  );
  await initI18n('ru');
  await tick(0);
  expect(screen.getByRole('link', { name: 'checkout 14' }).closest('p')?.textContent).toBe(
    'Чаще всего начинались за 24\u00a0ч: checkout 14, NodeClockSkew 9',
  );
});

test('Dashboard says nothing of the rules while they all work', async () => {
  await load(() => json(200, fixture));
  expect(document.querySelector('main a[href^="/rules"]')).toBe(null);
});

test('Dashboard menu has no rules and calls the silences Заглушено', async () => {
  await initI18n('ru');
  await load(() => json(200, fixture));
  expect([...document.querySelectorAll('header nav a')].map((a) => a.textContent)).toEqual([
    'Дашборд',
    'Алерты',
    'Заглушено',
  ]);
});

test('Dashboard names the cluster of noisy rows when they come from several', async () => {
  await load(() =>
    json(200, {
      ...fixture,
      noisy_24h: [
        { cluster: 'prod-1', app: 'checkout', alertname: '', count: 14 },
        { cluster: 'prod-2', app: 'checkout', alertname: '', count: 4 },
      ],
    }),
  );
  expect(href(screen.getByRole('link', { name: 'checkout (prod-1) 14' }))).toBe('/alerts?cluster=prod-1&app=checkout');
  expect(href(screen.getByRole('link', { name: 'checkout (prod-2) 4' }))).toBe('/alerts?cluster=prod-2&app=checkout');
});

test('Dashboard names a noisy app by its namespace and keeps it in the link', async () => {
  await load(() =>
    json(200, {
      ...fixture,
      noisy_24h: [
        { cluster: 'prod-1', namespace: 'shop', app: 'checkout', alertname: '', count: 14 },
        { cluster: 'prod-1', namespace: 'shop2', app: 'checkout', alertname: '', count: 4 },
      ],
    }),
  );
  expect(href(screen.getByRole('link', { name: 'shop/checkout 14' }))).toBe(
    '/alerts?cluster=prod-1&app=checkout&label.namespace=shop',
  );
  expect(href(screen.getByRole('link', { name: 'shop2/checkout 4' }))).toBe(
    '/alerts?cluster=prod-1&app=checkout&label.namespace=shop2',
  );
});

// firingRow is the row of the table "Горит сейчас" whose object is object.
const firingRow = (object: string) => screen.getByRole('rowheader', { name: object }).closest('tr') as HTMLElement;
// links lists the text and href of each link of el.
const links = (el: Element) => [...el.querySelectorAll('a')].map((a) => [a.textContent, a.getAttribute('href')]);
// cells lists the text of the cells of the row of object.
const cells = (object: string) => [...firingRow(object).children].map((c) => c.textContent);

test('Dashboard shows the firing rows in three tables of one panel', async () => {
  await initI18n('ru');
  const { container } = await load(() => json(200, fixture));
  const panel = screen.getByRole('heading', { name: 'Горит сейчас' }).closest('section') as HTMLElement;
  expect(href(within(panel).getByRole('link', { name: 'все в ленте' }))).toBe('/alerts?status=firing');
  expect(within(panel).getAllByRole('heading', { level: 3 }).map((h) => h.textContent)).toEqual([
    'Приложения',
    'Инфраструктура',
    'Горят дольше суток',
  ]);
  const tables = within(panel).getAllByRole('table');
  expect(tables.length).toBe(3);
  for (const table of tables) {
    const heads = [...table.querySelectorAll('thead th')];
    expect(heads.map((th) => th.textContent)).toEqual(['Объект', 'Кластер', 'Важность', 'Алерты', 'Горит с', 'Причина', '']);
    expect(heads.at(-1)?.getAttribute('aria-label')).toBe('Действие');
    expect(heads.every((th) => th.getAttribute('scope') === 'col')).toBe(true);
  }
  expect(container.querySelector('details')).toBe(null);
});

// many is n rows of apps of their own, the first one critical.
const many = (n: number) =>
  Array.from({ length: n }, (_, i) => ({
    ...(fixture.chronic[0] as (typeof fixture.chronic)[0]),
    app: `app-${i}`,
    alert_id: 100 + i,
    severity: i === 0 ? 'critical' : 'warning',
  }));

test('Dashboard shows the first 15 rows of a table and the rest on demand', async () => {
  await load(() => json(200, { ...fixture, apps: many(47), infra: [], chronic: [] }));
  const rows = () => screen.getAllByRole('rowheader').length;
  expect(rows()).toBe(15);
  fireEvent.click(screen.getByRole('button', { name: '32 more' }));
  expect(rows()).toBe(47);
  fireEvent.click(screen.getByRole('button', { name: 'less' }));
  expect(rows()).toBe(15);
});

test('Dashboard asks for no more when the rows fit', async () => {
  await load(() => json(200, { ...fixture, apps: many(15), infra: [], chronic: [] }));
  expect(screen.getAllByRole('rowheader').length).toBe(15);
  expect(screen.queryByRole('button', { name: /more$/ })).toBe(null);
});

test('Dashboard folds a long list of what fires over a day, telling its severities', async () => {
  const { container } = await load(() => json(200, { ...fixture, chronic: many(6) }));
  const details = container.querySelector('details');
  expect(details?.open).toBe(false);
  expect(details?.querySelector('summary')?.textContent?.trim()).toBe('Firing over a day 6 objects critical 1 warning 5');
  expect(details?.querySelectorAll('tbody tr').length).toBe(6);
  cleanup();
  // The number of the objects is that of the one severity too.
  const same = many(6).map((r) => ({ ...r, severity: 'warning' }));
  await load(() => json(200, { ...fixture, chronic: same }));
  expect(document.querySelector('details > summary')?.textContent?.trim()).toBe('Firing over a day 6 objects warning');
});

// Phones lay the rows out as cards; the roles keep them a table to screen
// readers, which WebKit would drop with the display change.
test('Dashboard firing tables carry their roles', async () => {
  const { container } = await load(() => json(200, fixture));
  const roles = [...container.querySelectorAll('table.firing, table.firing *:is(thead, tbody, tr, th, td)')].map(
    (e) => [e.tagName, e.getAttribute('scope'), e.getAttribute('role')],
  );
  const want: Record<string, string> = {
    TABLE: 'table',
    THEAD: 'rowgroup',
    TBODY: 'rowgroup',
    TR: 'row',
    THcol: 'columnheader',
    THrow: 'rowheader',
    TD: 'cell',
  };
  expect(roles.length).toBeGreaterThan(0);
  for (const [tag, scope, role] of roles) {
    expect(role, `${tag} ${scope}`).toBe(want[tag === 'TH' ? `TH${scope}` : (tag ?? '')]);
  }
});

test('Dashboard shows no table for an empty list', async () => {
  await initI18n('ru');
  await load(() => json(200, { ...fixture, infra: [] }));
  expect(screen.getAllByRole('heading', { level: 3 }).map((h) => h.textContent)).toEqual([
    'Приложения',
    'Горят дольше суток',
  ]);
  expect(screen.getAllByRole('table').length).toBe(2);
});

test('Dashboard links the app of a firing row and each of its alertnames to the feed', async () => {
  await load(() => json(200, fixture));
  // The same app name in another namespace is another app.
  const row = firingRow('shop/checkout');
  expect(links(row)).toEqual([
    ['shop/checkout', '/alerts?cluster=prod-1&app=checkout&status=firing&label.namespace=shop'],
    [
      'KubePodCrashLooping',
      '/alerts?cluster=prod-1&app=checkout&alertname=KubePodCrashLooping&status=firing&label.namespace=shop',
    ],
    [
      'HighHTTP5xxRate',
      '/alerts?cluster=prod-1&app=checkout&alertname=HighHTTP5xxRate&status=firing&label.namespace=shop',
    ],
  ]);
  // The cluster is text: its tile links it.
  expect(cells('shop/checkout').slice(0, 4)).toEqual([
    'shop/checkout',
    'prod-1',
    'critical',
    'KubePodCrashLooping x2, HighHTTP5xxRate',
  ]);
});

test('Dashboard links the node of a firing row and its alertname to the feed', async () => {
  await load(() => json(200, fixture));
  expect(links(firingRow('worker-1'))).toEqual([
    ['worker-1', '/alerts?cluster=prod-1&node=worker-1&status=firing'],
    ['NodeNetworkDown', '/alerts?cluster=prod-1&alertname=NodeNetworkDown&node=worker-1&status=firing'],
  ]);
});

test('Dashboard names a row on several nodes or on none by text and links only its alertnames', async () => {
  await initI18n('ru');
  await load(() => json(200, fixture));
  expect(links(firingRow('на 3 нодах'))).toEqual([
    ['NodeClockSkew', '/alerts?cluster=prod-2&alertname=NodeClockSkew&status=firing'],
  ]);
  expect(within(firingRow('на 3 нодах')).queryByRole('button')).toBe(null);
  expect(links(firingRow('кластер'))).toEqual([
    ['KubeAPIDown', '/alerts?cluster=prod-1&alertname=KubeAPIDown&status=firing'],
  ]);
  expect(within(firingRow('кластер')).queryByRole('button')).toBe(null);
});

test('Dashboard shows since when and why a row fires', async () => {
  await load(() => json(200, fixture));
  expect(cells('shop/checkout').slice(4, 6)).toEqual(['13:50 (1h 10m)', 'OOMKilled x4']);
  // Over a day: the date comes with the time.
  expect(cells('batch')[4]).toBe('Dec 16, 10:00 (2d 5h)');
  // Without a namespace label the app stands alone.
  expect(links(firingRow('batch'))[0]).toEqual(['batch', '/alerts?cluster=prod-1&app=batch&status=firing']);
  expect(cells('worker-1')[5]).toBe('');
});

test('Dashboard keeps a reason for no target it has no words for in the title', async () => {
  const [app] = fixture.apps;
  if (!app) throw new Error('no app row');
  await load(() => json(200, { ...fixture, apps: [{ ...app, hint: { no_target: 'boom' } }] }));
  const cell = firingRow('shop/checkout').children[5] as HTMLElement;
  expect([cell.textContent, cell.title]).toEqual(['snapshot not taken', 'boom']);
});

const presets = {
  source: 'am-1',
  presets: [
    { kind: 'alert', matchers: [{ name: 'pod', value: 'batch-1', is_regex: false, is_equal: true }] },
    { kind: 'app', matchers: [{ name: 'app', value: 'batch', is_regex: false, is_equal: true }] },
    { kind: 'node', matchers: [{ name: 'node', value: 'worker-1', is_regex: false, is_equal: true }] },
  ],
  default_duration: '1h',
  max_duration: '168h',
};

const silenceRoutes: Routes = {
  'GET /api/v1/alerts/3': () => json(200, makeAlert({ id: 3, app: 'batch', alertname: 'JobFailed' })),
  'GET /api/v1/alerts/3/silence': () => json(200, presets),
  'GET /api/v1/alerts/8': () => json(200, makeAlert({ id: 8, app: '', node: 'worker-1', alertname: 'NodeNetworkDown' })),
  'GET /api/v1/alerts/8/silence': () => json(200, presets),
  'POST /api/v1/silences/preview': () =>
    json(200, { matched: 1, unanswered_peers: 0, alerts: [], confirm_reasons: [] }),
};

// batchIn is the fixture with its chronic row batch in namespace jobs.
const batchIn = { ...fixture, chronic: fixture.chronic.map((r) => ({ ...r, namespace: 'jobs' })) };

test('Dashboard offers Silence on a firing row of one alertname, with the preset of its object', async () => {
  await initI18n('ru');
  await load(() => json(200, batchIn), silenceRoutes);
  // Two alertnames: the app preset would silence only one of them.
  expect(within(firingRow('shop/checkout')).queryByRole('button')).toBe(null);

  fireEvent.click(screen.getByRole('button', { name: 'Заглушить JobFailed у jobs/batch' }));
  await tick(0);
  const dialog = screen.getByRole('dialog');
  expect((within(dialog).getByRole('radio', { name: 'этот алерт у приложения' }) as HTMLInputElement).checked).toBe(
    true,
  );
  fireEvent.click(within(dialog).getByRole('button', { name: 'Отмена' }));
  expect(screen.queryByRole('dialog')).toBe(null);

  fireEvent.click(screen.getByRole('button', { name: 'Заглушить NodeNetworkDown у worker-1' }));
  await tick(0);
  expect((screen.getByRole('radio', { name: 'этот алерт на ноде' }) as HTMLInputElement).checked).toBe(true);
});

// Its pods' alerts do not name the deployment: the snapshot does.
test('Dashboard offers to silence the whole deployment of a row of several alertnames', async () => {
  const [app] = fixture.apps;
  const row = { ...app, hint: { deployment: 'checkout-42' } };
  await load(() => json(200, { ...fixture, apps: [row] }));
  const button = within(firingRow('shop/checkout')).getByRole('button');
  expect(button.title).toBe('Silence the deployment checkout-42 and its pods');
});

test('Dashboard tile tells the inhibited alerts and leads to them', async () => {
  const [c] = fixture.clusters;
  await load(() => json(200, { ...fixture, clusters: [{ ...c, silenced: 0, inhibited: 3 }] }));
  const link = screen.getByRole('link', { name: 'inhibited 3' });
  expect(href(link)).toBe(`/alerts?cluster=${c?.name}&status=firing&inhibited=include`);
});

// The app preset matches the namespace too: without one there is no preset
// for the row, and no Silence.
test('Dashboard offers no Silence on an app row without a namespace', async () => {
  await load(() => json(200, fixture));
  expect(within(firingRow('batch')).queryByRole('button')).toBe(null);
});

// An icon has no text: its name is also its tooltip.
test('Dashboard silences a row by an icon that names itself', async () => {
  await load(() => json(200, batchIn));
  const button = screen.getByRole('button', { name: 'Silence JobFailed for jobs/batch' });
  expect(button.title).toBe('Silence JobFailed for jobs/batch');
  expect(button.textContent).toBe('');
  expect(button.querySelector('svg')?.getAttribute('aria-hidden')).toBe('true');
});

test('Dashboard offers no Silence to a user without the right', async () => {
  await load(() => json(200, batchIn), cannotSilence);
  expect(firingRow('jobs/batch')).toBeTruthy();
  expect(screen.queryAllByRole('button', { name: /^Silence/ })).toEqual([]);
});

test('Dashboard loads again once a silence from it is created', async () => {
  let loads = 0;
  await load(
    () => {
      loads++;
      return json(200, batchIn);
    },
    { ...silenceRoutes, 'POST /api/v1/silences': () => json(201, { id: 'new' }) },
  );
  fireEvent.click(screen.getByRole('button', { name: 'Silence JobFailed for jobs/batch' }));
  await tick(0);
  fireEvent.change(screen.getByLabelText(/^Comment/), { target: { value: 'batch rerun' } });
  await tick(0);
  expect(loads).toBe(1);
  fireEvent.click(screen.getByRole('button', { name: 'Create silence' }));
  await tick(0);
  expect(screen.queryByRole('dialog')).toBe(null);
  expect(loads).toBe(2);
});

// A 404 is an alert gone from the store: asking again will not bring it back.
test('Dashboard says in the dialog when the alert to silence fails to load, and when it is gone', async () => {
  let status = 500;
  await load(() => json(200, fixture), { 'GET /api/v1/alerts/8': () => json(status, { error: 'x' }) });
  fireEvent.click(screen.getByRole('button', { name: 'Silence NodeNetworkDown for worker-1' }));
  await tick(0);
  const dialog = screen.getByRole('dialog', { name: 'Silence the alert' });
  const buttons = () => within(dialog).getAllByRole('button').map((b) => b.textContent);
  expect(within(dialog).getByRole('alert').textContent).toBe('Could not load the data.');
  expect(buttons()).toEqual(['Try again', 'Cancel']);

  status = 404;
  fireEvent.click(within(dialog).getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect(within(dialog).getByRole('alert').textContent).toBe('This alert is gone.');
  expect(buttons()).toEqual(['Close']);
  fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }));
  expect(screen.queryByRole('dialog')).toBe(null);
});

test('Dashboard warns when the firing rows were cut', async () => {
  await load(() => json(200, { ...fixture, truncated: true }));
  expect(screen.getByText(/^More than 5000 alerts are firing/)).toBeTruthy();
});

test('Dashboard offers a retry when the first load fails', async () => {
  let offline = true;
  await load(() => (offline ? Promise.reject(new TypeError('Failed to fetch')) : json(200, fixture)));
  expect(screen.getByRole('alert').textContent).toBe('Could not load the data.');

  offline = false;
  await act(() => screen.getByRole('button', { name: 'Try again' }).click());
  await tick(0);
  expect(screen.queryByRole('alert')).toBe(null);
  expect(clusterRow('prod-3')?.textContent).toBe('prod-30 alerts');
});

// tileOf is the tile of cluster name, for within().
const tileOf = (name: string) => clusterRow(name) as HTMLElement;

test('Dashboard offers a refresh on each tile, outside its links', async () => {
  await load(() => json(200, fixture));
  expect(screen.getAllByRole('button', { name: /^Refresh / })).toHaveLength(fixture.clusters.length);
  for (const { name } of fixture.clusters) {
    const refresh = within(tileOf(name)).getByRole('button', { name: `Refresh ${name}` });
    expect(refresh.title).toBe(`Refresh ${name}`);
    expect(refresh.closest('a')).toBe(null);
  }
});

test('Dashboard names the refresh in Russian', async () => {
  await initI18n('ru');
  await load(() => json(200, fixture));
  expect(within(tileOf('prod-1')).getByRole('button', { name: 'Обновить prod-1' }).title).toBe('Обновить prod-1');
});

test('Dashboard refresh polls the cluster, off while it runs, then loads again', async () => {
  let loads = 0;
  let posts = 0;
  let answer: (r: Response) => void = () => undefined;
  await load(
    () => {
      loads++;
      return json(200, fixture);
    },
    {
      'POST /api/v1/clusters/prod-1/refresh': () => {
        posts++;
        return new Promise<Response>((resolve) => {
          answer = resolve;
        });
      },
    },
  );
  const refresh = () => within(tileOf('prod-1')).getByRole<HTMLButtonElement>('button', { name: 'Refresh prod-1' });
  fireEvent.click(refresh());
  await tick(0);
  expect(posts).toBe(1);
  expect(refresh().disabled).toBe(true);
  expect(loads).toBe(1);

  answer(new Response(null, { status: 204 }));
  await tick(0);
  expect(refresh().disabled).toBe(false);
  expect(loads).toBe(2);
  expect(screen.queryByRole('alert')).toBe(null);
});

test('Dashboard says on the tile that a refresh failed, the page stays', async () => {
  await load(() => json(200, fixture), {
    'POST /api/v1/clusters/prod-3/refresh': () => json(500, { error: 'internal error' }),
  });
  const tile = tileOf('prod-3');
  fireEvent.click(within(tile).getByRole('button', { name: 'Refresh prod-3' }));
  await tick(0);
  expect(screen.getAllByRole('alert')).toEqual([within(tile).getByRole('alert')]);
  expect(within(tile).getByRole('alert').textContent).toBe('Could not refresh the data.');
  expect(within(tile).getByRole<HTMLButtonElement>('button', { name: 'Refresh prod-3' }).disabled).toBe(false);
  expect(clusterRow('prod-1')?.textContent).toContain('silenced 2');
});

test('Dashboard clears a failed refresh once the dashboard loads again', async () => {
  let loads = 0;
  // Each answer carries its own server time, as the API's do.
  const later = () => ({ ...fixture, now: new Date(Date.parse(fixture.now) + 15_000 * loads++).toISOString() });
  await load(() => json(200, later()), {
    'POST /api/v1/clusters/prod-3/refresh': () => json(500, { error: 'internal error' }),
  });
  fireEvent.click(within(tileOf('prod-3')).getByRole('button', { name: 'Refresh prod-3' }));
  await tick(0);
  expect(within(tileOf('prod-3')).getByRole('alert').textContent).toBe('Could not refresh the data.');

  await tick(15_000);
  expect(loads).toBe(2);
  expect(within(tileOf('prod-3')).queryByRole('alert')).toBe(null);
});

// The stored counts of a cluster without data are stale: they do not count,
// and what fires in a cluster that is not heard from is not known.
test('Dashboard tells in the tab how many alerts fire, and nothing of none', async () => {
  const title = async (...states: string[]) => {
    await load(() => json(200, { ...fixture, clusters: fixture.clusters.filter((c) => states.includes(c.state)) }));
    const got = document.title;
    cleanup();
    return got;
  };
  expect(await title('firing', 'ok')).toBe('(9) alertdesk');
  expect(await title('ok')).toBe('alertdesk');
  expect(await title('firing', 'no_data', 'ok')).toBe('(9+?) alertdesk');
  expect(await title('no_data', 'ok')).toBe('(?) alertdesk');
  expect(await title('no_heartbeat')).toBe('(2+?) alertdesk');
});

// A page in the background asks for nothing, and there its tab is all one sees.
test('Dashboard says of when the count in the tab is once it is not updated', async () => {
  let hidden = false;
  let answer = () => json(200, { ...fixture, clusters: fixture.clusters.filter((c) => c.state === 'firing') });
  vi.spyOn(document, 'hidden', 'get').mockImplementation(() => hidden);
  const show = (h: boolean) => {
    hidden = h;
    act(() => document.dispatchEvent(new Event('visibilitychange')));
  };
  await load(() => answer());
  expect(document.title).toBe('(9) alertdesk');
  show(true);
  expect(document.title).toBe('(9 at 15:00) alertdesk');
  show(false);
  expect(document.title).toBe('(9) alertdesk');

  // Nothing fired then: a bare name would say so of now.
  answer = () => json(200, { ...fixture, clusters: fixture.clusters.filter((c) => c.state === 'ok') });
  await tick(60_000);
  expect(document.title).toBe('alertdesk');
  show(true);
  expect(document.title).toBe('(0 at 15:01) alertdesk');
  show(false);
  answer = () => json(500, { error: 'internal error' });
  await tick(60_000);
  expect(document.title).toBe('(0 at 15:01) alertdesk');
});

test('Dashboard has its name as a heading for screen readers', async () => {
  await load(() => json(200, fixture));
  expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('Dashboard');
});

// "20:43 (2 h 23 min)" may break between the two alone.
test('Dashboard keeps the time and the duration of a firing row whole', async () => {
  await load(() => json(200, fixture));
  const cell = firingRow('shop/checkout').querySelector('.since');
  expect([...(cell?.children ?? [])].map((e) => e.textContent)).toEqual(['13:50', '(1h 10m)']);
  expect(cell?.textContent).toBe('13:50 (1h 10m)');
});
