// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import type { Alert, Dashboard, Page } from '../api/types';
import { App } from '../App';
import { initI18n } from '../i18n';
import { makeAlert } from '../test/alert';
import { cannotSilence, fetchStub, json, signedIn, type Routes } from '../test/fetchStub';

const now = '2026-12-18T15:00:00Z';

const dashboard: Dashboard = {
  now,
  clusters: [
    { name: 'prod-1', state: 'firing', counts: { warning: 1 }, silenced: 0, inhibited: 0 },
    { name: 'prod-2', state: 'no_data', since: '2026-12-18T02:14:00Z', reason: 'x509', counts: {}, silenced: 0, inhibited: 0 },
  ],
  apps: [],
  infra: [],
  chronic: [],
  resolved_12h: {},
  noisy_24h: [],
  broken_rules: 0,
  broken_rule_sources: [],
  truncated: false,
};

const page = (items: Alert[], next_cursor = ''): Page => ({
  items,
  next_cursor,
  truncated: false,
  silenced_hidden: 0,
  firing: items.filter((a) => a.status === 'firing').length,
  resolved: items.filter((a) => a.status === 'resolved').length,
});

// resolved is a resolved row that started at start and ended at end (HH:MM today).
const resolved = (id: number, start: string, end: string, p: Partial<Alert> = {}) =>
  makeAlert({
    id,
    status: 'resolved',
    starts_at: `2026-12-18T${start}:00Z`,
    ends_at: `2026-12-18T${end}:00Z`,
    resolved_by: 'am',
    ...p,
  });

function LocationProbe() {
  const l = useLocation();
  return <output data-testid="location">{l.pathname + l.search}</output>;
}

const location = () => screen.getByTestId('location').textContent;

// row is the table row of the alert with id, undefined when it is not shown.
const row = (id: number) =>
  screen
    .queryAllByRole('link')
    .find((a) => a.getAttribute('href') === `/a/${id}` && a.closest('tr'))
    ?.closest('tr') ?? undefined;

// head is the header row of the group titled title, a link or not.
const head = (title: string) =>
  screen.getByText(title, { selector: '.group h2, .group h2 a' }).closest('.group') as HTMLElement;

// tick moves the fake clock and lets the answered fetches settle.
async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

let requests: URLSearchParams[] = [];

// load renders the feed at path; answer answers GET /api/v1/alerts.
async function load(path: string, answer: (q: URLSearchParams) => Response | Promise<Response>, routes?: Routes) {
  requests = [];
  fetchStub({
    ...signedIn,
    'GET /api/v1/dashboard': () => json(200, dashboard),
    'GET /api/v1/alerts': (req) => {
      const q = new URL(req.url).searchParams;
      requests.push(q);
      return answer(q);
    },
    ...routes,
  });
  render(
    <MemoryRouter initialEntries={[path]}>
      <App />
      <LocationProbe />
    </MemoryRouter>,
  );
  await tick(0);
}

beforeEach(async () => {
  await initI18n('en');
  vi.useFakeTimers({
    now: new Date(now),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('Feed marks alerts of a no_data cluster', async () => {
  await load('/alerts', () =>
    json(
      200,
      page([
        makeAlert({ id: 1, cluster: 'prod-2' }),
        makeAlert({ id: 2, cluster: 'prod-1', alertname: 'HighErrorRate' }),
      ]),
    ),
  );
  expect(row(1)?.textContent).toContain('firing');
  expect(row(1)?.textContent).toContain('state unknown');
  expect(row(2)?.textContent).not.toContain('state unknown');
});

test('Feed doubts the alerts that ended with the heartbeat of their cluster', async () => {
  const silent: Dashboard = {
    ...dashboard,
    clusters: dashboard.clusters.map((c) => ({ ...c, state: 'no_heartbeat', since: '2026-12-18T14:00:00Z' })),
  };
  await load(
    '/alerts',
    () =>
      json(
        200,
        page([
          makeAlert({ id: 1, alertname: 'Fires' }),
          resolved(2, '13:00', '13:58', { alertname: 'EndedWith' }),
          resolved(3, '12:00', '13:00', { alertname: 'EndedBefore' }),
        ]),
      ),
    { 'GET /api/v1/dashboard': () => json(200, silent) },
  );
  expect([1, 2, 3].map((id) => row(id)?.textContent.includes('state unknown'))).toEqual([false, true, false]);
});

test('Feed puts a filter change into the URL and refetches', async () => {
  await load('/alerts?cluster=prod-1', () => json(200, page([])));
  expect(requests.map(String)).toEqual(['cluster=prod-1']);

  fireEvent.change(screen.getByLabelText('Status'), { target: { value: 'resolved' } });
  await tick(0);
  expect(location()).toBe('/alerts?cluster=prod-1&status=resolved');
  expect(requests.map(String)).toEqual(['cluster=prod-1', 'cluster=prod-1&status=resolved']);

  fireEvent.click(screen.getByLabelText('critical'));
  fireEvent.change(screen.getByLabelText('Period'), { target: { value: '6h' } });
  await tick(0);
  expect(location()).toBe('/alerts?cluster=prod-1&status=resolved&severity=critical&range=6h');
  expect(requests.at(-1)?.toString()).toBe(
    'cluster=prod-1&status=resolved&severity=critical&started_from=2026-12-18T09%3A00%3A00.000Z',
  );
});

// selected is the text of the chosen option of the select labelled label.
const selected = (label: string) => (screen.getByLabelText(label) as HTMLSelectElement).selectedOptions[0]?.textContent;

test('Feed shows a start window as the period, sends it as it is and drops it for a period', async () => {
  await load('/alerts?cluster=dev&started_from=2026-12-18T14:28:00Z&started_to=2026-12-18T14:58:00Z', () =>
    json(200, page([])),
  );
  expect(selected('Period')).toBe('started 14:28 - 14:58');
  expect(requests.map(String)).toEqual([
    'cluster=dev&started_from=2026-12-18T14%3A28%3A00Z&started_to=2026-12-18T14%3A58%3A00Z',
  ]);

  fireEvent.change(screen.getByLabelText('Period'), { target: { value: '1h' } });
  await tick(0);
  expect(location()).toBe('/alerts?cluster=dev&range=1h');
});

test('Feed has no period until one is chosen, and 24 h is one', async () => {
  await load('/alerts', () => json(200, page([])));
  expect(selected('Period')).toBe('all');
  expect(requests.map(String)).toEqual(['']);

  fireEvent.change(screen.getByLabelText('Period'), { target: { value: '24h' } });
  await tick(0);
  expect(location()).toBe('/alerts?range=24h');
  expect(selected('Period')).toBe('1d');
  expect(chip('range=1d')).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Filters (1)' })).toBeTruthy();
  expect(requests.at(-1)?.toString()).toBe('started_from=2026-12-17T15%3A00%3A00.000Z');

  fireEvent.change(screen.getByLabelText('Period'), { target: { value: '' } });
  await tick(0);
  expect(location()).toBe('/alerts');
  expect(requests.at(-1)?.toString()).toBe('');
});

test('Feed drops a start window for all alerts', async () => {
  await load('/alerts?cluster=dev&started_from=2026-12-18T14:28:00Z', () => json(200, page([])));
  fireEvent.change(screen.getByLabelText('Period'), { target: { value: '' } });
  await tick(0);
  expect(location()).toBe('/alerts?cluster=dev');
});

test('Feed words a window that has only one side, in the select as in the chip', async () => {
  await load('/alerts?from=2026-12-18T03:00:00Z', () => json(200, page([])));
  expect(selected('Period')).toBe('since 03:00');
  expect(chip('since 03:00')).toBeTruthy();
  cleanup();
  await load('/alerts?to=2026-12-18T14:58:00Z', () => json(200, page([])));
  expect(selected('Period')).toBe('until 14:58');
  expect(chip('until 14:58')).toBeTruthy();
});

test('Feed words a start window that has only its end', async () => {
  await load('/alerts?started_to=2026-12-18T14:58:00Z', () => json(200, page([])));
  expect(selected('Period')).toBe('started before 14:58');
});

test('Feed filters by fingerprint and shows it as a chip that removes it', async () => {
  await load('/alerts?fingerprint=0123456789abcdef', () => json(200, page([])));
  expect(requests.at(-1)?.get('fingerprint')).toBe('0123456789abcdef');
  fireEvent.click(screen.getByRole('button', { name: 'Remove fingerprint=0123456789abcdef' }));
  await tick(0);
  expect(location()).toBe('/alerts');
});

test('Feed filters by the two silences of a deployment and shows them as one chip', async () => {
  const ids = ['0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40', '7e2b9a10-1111-4222-8333-444455556666'];
  await load(`/alerts?silence=${ids.join('&silence=')}`, () => json(200, page([])));
  expect(requests.at(-1)?.getAll('silence')).toEqual(ids);
  fireEvent.click(screen.getByRole('button', { name: 'Remove one silence' }));
  await tick(0);
  expect(location()).toBe('/alerts');
});

// chip is the chip of the filter worded text, "name=value".
const chip = (text: string) => screen.getByText(text, { selector: '.chip' });

test('Feed shows the filters as chips "name=value", the app in its namespace, removed together', async () => {
  await load('/alerts?source=dev&app=checkout&label.namespace=shop&alertname=X', () => json(200, page([])));
  ['source=dev', 'app=shop/checkout', 'alertname=X'].forEach((text) => expect(chip(text)).toBeTruthy());
  expect(screen.queryByText('namespace=shop', { selector: '.chip' })).toBe(null);
  fireEvent.click(screen.getByRole('button', { name: 'Remove app=shop/checkout' }));
  await tick(0);
  expect(location()).toBe('/alerts?source=dev&alertname=X');
});

// On phones the drawer hides the controls: their chips stand outside it and
// show while it is closed (styles.css), the button counts every filter.
test('Feed counts the filters on the drawer button and keeps their chips outside the drawer', async () => {
  await load('/alerts?cluster=dev&status=firing&severity=critical&app=checkout&label.namespace=shop', () =>
    json(200, page([])),
  );
  expect(screen.getByRole('button', { name: 'Filters (4)' }).getAttribute('aria-expanded')).toBe('false');
  const chips = ['cluster=dev', 'app=shop/checkout', 'status=firing', 'severity=critical'].map(chip);
  chips.forEach((c) => expect(c.closest('.filters')).toBe(null));
  expect(chips.map((c) => c.classList.contains('control'))).toEqual([true, false, true, true]);
});

test('Feed names the drawer button without a count when nothing filters', async () => {
  await load('/alerts?group=none', () => json(200, page([])));
  expect(screen.getByRole('button', { name: 'Filters' }).getAttribute('aria-expanded')).toBe('false');
  expect(document.querySelector('.chip')).toBe(null);
});

test('Feed applies the search 500 ms after typing stops or on Enter', async () => {
  await load('/alerts', () => json(200, page([])));
  const search = screen.getByLabelText('Search');
  fireEvent.change(search, { target: { value: 'oom' } });
  await tick(499);
  expect(location()).toBe('/alerts');
  await tick(1);
  expect(location()).toBe('/alerts?q=oom');
  expect(requests.at(-1)?.get('q')).toBe('oom');

  fireEvent.change(screen.getByLabelText('Node'), { target: { value: 'worker-1' } });
  fireEvent.keyDown(screen.getByLabelText('Node'), { key: 'Enter' });
  await tick(0);
  expect(location()).toBe('/alerts?node=worker-1&q=oom');
});

test('Feed groups rows under a header and pauses while the user opens a group', async () => {
  let items = [
    makeAlert({ id: 1, app: 'payments', starts_at: '2026-12-18T14:30:00Z' }),
    resolved(2, '13:00', '13:06', { app: 'payments' }),
    resolved(3, '12:00', '12:10', { alertname: 'HighErrorRate', app: 'payments' }),
    makeAlert({ id: 4, alertname: 'HighErrorRate', app: 'shop', starts_at: '2026-12-18T14:48:00Z' }),
    resolved(6, '11:00', '11:10', { app: 'web' }),
    resolved(7, '10:00', '10:10', { app: 'web' }),
  ];
  await load('/alerts', () => json(200, page(items)));

  expect(head('payments')?.textContent).toContain('prod-1');
  expect(head('payments')?.textContent).toContain('KubePodCrashLooping x2, HighErrorRate');
  expect(head('payments')?.textContent).toContain('firing 1, resolved 2');
  // Open with no click: it has a firing row. Its rows name their alert.
  expect(row(2)?.textContent).toContain('lasted 6m');
  expect(row(3)?.textContent).toContain('HighErrorRate');
  // A group of one firing row is open like the others.
  expect(head('shop')?.textContent).toContain('firing 1, resolved 0');
  expect(row(4)).toBeTruthy();

  // Resolved only: closed until the user opens it, which pauses the list.
  expect(row(6)).toBe(undefined);
  const toggle = within(head('web') as HTMLElement).getByRole('button', { name: 'Alerts of the group: web' });
  fireEvent.click(toggle);
  expect(toggle.getAttribute('aria-expanded')).toBe('true');
  expect(row(6)).toBeTruthy();

  items = [makeAlert({ id: 5, alertname: 'TargetDown', app: 'db' }), ...items];
  await tick(15_000);
  expect(row(5)).toBe(undefined);
  expect(screen.getByRole('button', { name: '1 new' })).toBeTruthy();
});

test('Feed opens the groups with firing rows and leaves the resolved ones closed', async () => {
  await load('/alerts', () =>
    json(
      200,
      page([
        makeAlert({ id: 1, app: 'payments' }),
        resolved(2, '13:00', '13:06', { app: 'payments' }),
        resolved(3, '12:00', '12:10', { app: 'shop' }),
        resolved(4, '11:00', '11:10', { app: 'shop' }),
      ]),
    ),
  );
  const toggle = (title: string) =>
    within(head(title) as HTMLElement).getByRole('button', { name: `Alerts of the group: ${title}` });
  expect(toggle('payments').getAttribute('aria-expanded')).toBe('true');
  expect(row(1)).toBeTruthy();
  expect(row(2)).toBeTruthy();
  expect(toggle('shop').getAttribute('aria-expanded')).toBe('false');
  expect(row(3)).toBe(undefined);
});

// A group of one row is no different: the same toggle and counts, open
// while its row fires, folded once it is resolved, as the user leaves it.
test('Feed folds a group of one row like the others', async () => {
  await load('/alerts', () =>
    json(200, page([makeAlert({ id: 1, app: 'payments' }), resolved(2, '13:00', '13:06', { app: 'shop' })])),
  );
  const toggle = (title: string) =>
    within(head(title) as HTMLElement).getByRole('button', { name: `Alerts of the group: ${title}` });
  expect(head('payments')?.textContent).toContain('firing 1, resolved 0');
  expect(toggle('payments').getAttribute('aria-expanded')).toBe('true');
  expect(row(1)).toBeTruthy();
  expect(head('shop')?.textContent).toContain('firing 0, resolved 1');
  expect(toggle('shop').getAttribute('aria-expanded')).toBe('false');
  expect(row(2)).toBe(undefined);

  fireEvent.click(toggle('shop'));
  expect(toggle('shop').getAttribute('aria-expanded')).toBe('true');
  expect(row(2)).toBeTruthy();
  fireEvent.click(toggle('payments'));
  expect(toggle('payments').getAttribute('aria-expanded')).toBe('false');
  expect(row(1)).toBe(undefined);
});

// Without grouping there is nothing to fold: every alert shows its row, a
// resolved one too, and the title of each opens its card.
// Without grouping a row is one alert: no group header repeats it, and its
// object names the cluster and the app, as grouped by alert.
test('Feed shows every alert as a plain row without grouping, its alertname opening the card', async () => {
  await load('/alerts?group=none', () =>
    json(
      200,
      page([
        makeAlert({ id: 1, alertname: 'HighErrorRate', labels: { namespace: 'shop', pod: 'api-1' } }),
        resolved(2, '13:00', '13:06', { app: 'shop' }),
      ]),
    ),
  );
  expect(document.querySelector('main .group')).toBe(null);
  expect(screen.queryAllByRole('button', { name: /^Alerts of the group/ })).toEqual([]);
  expect(within(row(1) as HTMLElement).getByRole('link', { name: 'HighErrorRate' }).getAttribute('href')).toBe('/a/1');
  expect(row(1)?.children[3]?.textContent).toBe('prod-1 shop/api api-1');
  expect(row(2)?.children[3]?.textContent).toBe('prod-1 shop');
  expect(row(2)?.textContent).toContain('lasted 6m');
  // Each alert is still an item of the list, for the browser tests.
  expect([...document.querySelectorAll('main li[data-key]')].map((li) => li.getAttribute('data-key'))).toEqual([
    '1',
    '2',
  ]);
  // Each part of the object is a box of its own: a name breaks inside only
  // when it does not fit the cell alone (styles.css).
  expect([...(row(1)?.children[3]?.querySelectorAll('.part') ?? [])].map((p) => p.textContent)).toEqual([
    'prod-1',
    'shop/api',
    'api-1',
  ]);
});

// A list of buttons names each toggle by its group.
test('Feed names the toggle of each group by its group', async () => {
  await load('/alerts', () =>
    json(
      200,
      page([makeAlert({ id: 1, app: 'payments', labels: { namespace: 'shop' } }), makeAlert({ id: 2, app: '' })]),
    ),
  );
  const toggles = screen.getAllByRole('button', { name: /^Alerts of the group/ });
  expect(toggles.map((b) => b.getAttribute('aria-label'))).toEqual([
    'Alerts of the group: shop/payments',
    'Alerts of the group: no app',
  ]);
});

test('Feed follows the polls while only the groups open by default are open', async () => {
  let items = [makeAlert({ id: 1 }), makeAlert({ id: 2, starts_at: '2026-12-18T13:00:00Z' })];
  await load('/alerts', () => json(200, page(items)));
  expect(row(2)).toBeTruthy();

  items = [makeAlert({ id: 3, alertname: 'HighErrorRate' }), ...items];
  await tick(15_000);
  expect(row(3)).toBeTruthy();
  expect(screen.queryByRole('button', { name: '1 new' })).toBe(null);
});

test('Feed keeps a group the user opened open across a filter change', async () => {
  await load('/alerts', () => json(200, page([resolved(1, '13:00', '13:06'), resolved(2, '12:00', '12:10')])));
  const toggle = () => screen.getByRole('button', { name: /^Alerts of the group/ });
  expect(toggle().getAttribute('aria-expanded')).toBe('false');
  fireEvent.click(toggle());
  expect(row(1)).toBeTruthy();

  fireEvent.change(screen.getByLabelText('Status'), { target: { value: 'resolved' } });
  await tick(0);
  expect(location()).toBe('/alerts?status=resolved');
  expect(requests).toHaveLength(2);
  expect(toggle().getAttribute('aria-expanded')).toBe('true');
  expect(row(1)).toBeTruthy();
});

test('Feed shows the 5 newest rows of a group and the rest on request', async () => {
  await load('/alerts', () =>
    json(200, page([1, 2, 3, 4, 5, 6, 7].map((i) => makeAlert({ id: i, starts_at: `2026-12-18T14:0${i}:00Z` })))),
  );
  expect(row(7)).toBeTruthy();
  expect(row(3)).toBeTruthy();
  expect(row(2)).toBe(undefined);
  fireEvent.click(screen.getByRole('button', { name: '2 more' }));
  expect(row(1)).toBeTruthy();
  expect(screen.queryByRole('button', { name: '2 more' })).toBe(null);
});

test('Feed keeps the list while scrolled down and shows it on "N new"', async () => {
  let items = [makeAlert({ id: 1 })];
  await load('/alerts', () => json(200, page(items)));
  expect(row(1)).toBeTruthy();

  const scrollTo = vi.fn(() => {
    vi.stubGlobal('scrollY', 0);
    window.dispatchEvent(new Event('scroll'));
  });
  vi.stubGlobal('scrollTo', scrollTo);
  vi.stubGlobal('scrollY', 300);
  act(() => {
    window.dispatchEvent(new Event('scroll'));
  });

  items = [makeAlert({ id: 2, app: 'shop' }), ...items];
  await tick(15_000);
  expect(requests).toHaveLength(2);
  expect(row(2)).toBe(undefined);

  fireEvent.click(screen.getByRole('button', { name: '1 new' }));
  expect(row(2)).toBeTruthy();
  expect(scrollTo).toHaveBeenCalledWith(0, 0);
  expect(screen.queryByRole('button', { name: '1 new' })).toBe(null);

  // Back at the top the list follows the polls again.
  items = [makeAlert({ id: 3, app: 'web' }), ...items];
  await tick(15_000);
  expect(row(3)).toBeTruthy();
});

test('Feed loads more resolved rows with the cursor', async () => {
  await load('/alerts?status=resolved', (q) =>
    json(
      200,
      q.get('cursor') === 'c2'
        ? page([resolved(3, '10:00', '10:05', { app: 'web' })])
        : page([resolved(1, '14:00', '14:05'), resolved(2, '13:00', '13:05', { app: 'shop' })], 'c2'),
    ),
  );
  fireEvent.click(screen.getByRole('button', { name: 'Load more resolved' }));
  await tick(0);
  expect(requests.at(-1)?.toString()).toBe('status=resolved&cursor=c2');
  expect(head('web')).toBeTruthy();
  expect(screen.queryByRole('button', { name: 'Load more resolved' })).toBe(null);

  // The loaded pages pause the live update: the next poll does not drop them.
  await tick(15_000);
  expect(requests).toHaveLength(3);
  expect(head('web')).toBeTruthy();
});

// totals is the line above the list that counts the alerts under the filter.
const totals = () => document.querySelector('#alerts > p.muted')?.textContent;

test('Feed counts every alert under the filter, not the loaded ones', async () => {
  await load('/alerts', (q) =>
    json(
      200,
      q.has('cursor')
        ? { ...page([resolved(3, '10:00', '10:05')]), firing: 0, resolved: 0 }
        : { ...page([makeAlert({ id: 1 }), resolved(2, '13:00', '13:05')], 'c2'), firing: 5210, resolved: 3400 },
    ),
  );
  expect(totals()).toBe('firing 5210, resolved 3400');
  fireEvent.click(screen.getByRole('button', { name: 'Load more resolved' }));
  await tick(0);
  expect(row(3)).toBeTruthy();
  expect(totals()).toBe('firing 5210, resolved 3400');
});

test('Feed counts only the alerts of the chosen status, and none in an empty list', async () => {
  await load('/alerts', (q) =>
    json(200, page(q.has('q') ? [] : q.get('status') === 'resolved' ? [resolved(2, '13:00', '13:05')] : [makeAlert({ id: 1 })])),
  );
  fireEvent.change(screen.getByLabelText('Status'), { target: { value: 'firing' } });
  await tick(0);
  expect(totals()).toBe('firing 1');
  fireEvent.change(screen.getByLabelText('Status'), { target: { value: 'resolved' } });
  await tick(0);
  expect(totals()).toBe('resolved 1');
  fireEvent.change(screen.getByLabelText('Search'), { target: { value: 'x' } });
  await tick(500);
  expect([...document.querySelectorAll('#alerts > p')].map((p) => p.textContent)).toEqual(['No alerts for this filter.']);
});

// The totals are of the list shown: they wait with it, and moving alone (old
// alerts deleted) they are no update to offer.
test('Feed holds the totals while paused and offers no update for them alone', async () => {
  let deleted = 0;
  await load('/alerts', () => json(200, { ...page([makeAlert({ id: 1 })]), resolved: 900 - deleted }));
  deleted = 100;
  await tick(15_000);
  expect(totals()).toBe('firing 1, resolved 800');
  fireEvent.click(screen.getByRole('button', { name: 'Pause' }));
  deleted = 200;
  await tick(15_000);
  expect(totals()).toBe('firing 1, resolved 800');
  expect(screen.queryByRole('button', { name: 'Show the update' })).toBe(null);
  fireEvent.click(screen.getByRole('button', { name: 'Resume' }));
  expect(totals()).toBe('firing 1, resolved 700');
});

test('Feed tells how long a resolved row lasted, or when it was last seen if its source was lost or silent since', async () => {
  await load('/alerts', () =>
    json(
      200,
      page([
        resolved(1, '13:00', '14:05', { resolved_by: 'poll', updated_at: '2026-12-18T14:11:00Z' }),
        resolved(3, '11:00', '11:30', { resolved_by: 'source_removed', updated_at: '2026-12-18T11:31:00Z' }),
        resolved(2, '12:00', '12:06', { app: 'shop' }),
        resolved(4, '10:00', '10:20', { resolved_by: 'superseded', updated_at: '2026-12-18T10:21:00Z' }),
        resolved(5, '09:00', '09:10', { resolved_by: 'poll', updated_at: '2026-12-18T12:10:00Z' }),
      ]),
    ),
  );
  for (const toggle of screen.getAllByRole('button', { name: /^Alerts of the group/ })) {
    fireEvent.click(toggle);
  }
  expect(row(1)?.textContent).toContain('lasted 1h 5m, until 14:05');
  expect(row(3)?.textContent).toContain('last seen 11:30');
  expect(row(3)?.textContent).not.toContain('lasted');
  expect(row(2)?.textContent).toContain('lasted 6m, until 12:06');
  // Ended unseen between two polls, a new start in its place: as good as a poll.
  expect(row(4)?.textContent).toContain('lasted 20m, until 10:20');
  // Closed three hours after it was last seen: it may have burned all along.
  expect(row(5)?.textContent).toContain('last seen 09:10');
  expect(row(5)?.textContent).not.toContain('lasted');
});

test('Feed offers a retry when the first load fails', async () => {
  let fail = true;
  await load('/alerts', () =>
    fail ? json(500, { error: 'internal error' }) : json(200, page([makeAlert({ id: 1 })])),
  );
  expect(screen.getByRole('alert').textContent).toBe('Could not load the data.');

  fail = false;
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect(screen.queryByRole('alert')).toBe(null);
  expect(row(1)).toBeTruthy();
});

test('Feed shows the share text when the clipboard is missing', async () => {
  await load('/alerts?cluster=prod-1', () => json(200, page([])));
  fireEvent.click(screen.getByRole('button', { name: 'Chat text' }));
  await tick(0);
  const text = (screen.getByLabelText('Text to share') as HTMLInputElement).value;
  expect(text).toContain('/alerts?cluster=prod-1&to=2026-12-18T15%3A00%3A00.000Z');
});

test('Feed shares the link alone', async () => {
  await load('/alerts?cluster=prod-1&silenced=include', () => json(200, page([])));
  fireEvent.click(screen.getByRole('button', { name: 'Link' }));
  await tick(0);
  expect((screen.getByLabelText('Link to share') as HTMLInputElement).value).toBe(
    `${window.location.origin}/alerts?cluster=prod-1&to=2026-12-18T15%3A00%3A00.000Z&silenced=include`,
  );
});

test('Feed moves the window of a range at every poll and keeps the list', async () => {
  await load('/alerts?range=6h', () =>
    json(200, page([makeAlert({ id: 1 }), makeAlert({ id: 2, starts_at: '2026-12-18T13:00:00Z' })])),
  );
  expect(requests.at(-1)?.get('started_from')).toBe('2026-12-18T09:00:00.000Z');
  // A firing group is open; closed by the user it does not pause the list.
  fireEvent.click(screen.getByRole('button', { name: /^Alerts of the group/ }));

  await tick(15_000);
  expect(requests.at(-1)?.get('started_from')).toBe('2026-12-18T09:00:15.000Z');
  // The same list: the closed group stays closed.
  expect(screen.getByRole('button', { name: /^Alerts of the group/ }).getAttribute('aria-expanded')).toBe('false');
});

test('Feed says while paused by the user that it is paused, and resumes', async () => {
  await load('/alerts', () => json(200, page([])));
  const paused = 'The feed is paused: updates are not shown';
  expect(screen.queryByText(paused)).toBe(null);
  const pause = screen.getByRole('button', { name: 'Pause' });
  expect(pause.hasAttribute('aria-pressed')).toBe(false);
  fireEvent.click(pause);
  expect(screen.getByText(paused).getAttribute('role')).toBe('status');
  fireEvent.click(screen.getByRole('button', { name: 'Resume' }));
  expect(screen.getByRole('button', { name: 'Pause' })).toBeTruthy();
  expect(screen.queryByText(paused)).toBe(null);
});

test('Feed offers a changed answer while paused even without new alerts', async () => {
  let items = [makeAlert({ id: 1 })];
  await load('/alerts', () => json(200, page(items)));
  fireEvent.click(screen.getByRole('button', { name: 'Pause' }));

  await tick(15_000);
  expect(requests).toHaveLength(2);
  expect(screen.queryByRole('button', { name: 'Show the update' })).toBe(null);

  items = [resolved(1, '14:00', '14:59', { updated_at: '2026-12-18T15:00:10Z' })];
  await tick(15_000);
  expect(row(1)?.textContent).toContain('firing');
  vi.stubGlobal('scrollTo', vi.fn());
  fireEvent.click(screen.getByRole('button', { name: 'Show the update' }));
  // Resolved, its group folds as any other.
  expect(row(1)).toBe(undefined);
  fireEvent.click(screen.getByRole('button', { name: /^Alerts of the group/ }));
  expect(row(1)?.textContent).toContain('lasted 59m');
});

test('Feed says when loading more fails for any reason', async () => {
  await load('/alerts?status=resolved', (q) => {
    if (q.get('cursor')) {
      throw new Error('broken answer');
    }
    return json(200, page([resolved(1, '14:00', '14:05')], 'c2'));
  });
  const more = screen.getByRole('button', { name: 'Load more resolved' });
  fireEvent.click(more);
  await tick(0);
  expect(screen.getByRole('alert').textContent).toBe('Could not load the data.');
  expect((more as HTMLButtonElement).disabled).toBe(false);
});

test('Feed words the snapshot status', async () => {
  await load('/alerts', () => json(200, page([makeAlert({ id: 1, snapshot_status: 'pending' })])));
  expect(row(1)?.textContent).toContain('snapshot queued');
});

test('Feed warns when the firing rows are cut', async () => {
  await load('/alerts', () => json(200, { ...page([makeAlert({ id: 1 })]), truncated: true }));
  expect(screen.getByText('More than 5000 alerts are firing: only 5000 are shown, narrow the filter.')).toBeTruthy();
});

test('Feed shows inhibited alerts on request', async () => {
  await load('/alerts', () => json(200, page([])));
  fireEvent.click(screen.getByLabelText('show inhibited by a rule'));
  await tick(0);
  expect(location()).toBe('/alerts?inhibited=include');
  expect(requests.at(-1)?.get('inhibited')).toBe('include');
});

test('Feed counts the hidden silenced alerts and shows them on a click', async () => {
  await load('/alerts', (q) =>
    json(
      200,
      q.get('silenced')
        ? page([makeAlert({ id: 1, silenced_by: ['s1'] })])
        : { ...page([]), silenced_hidden: 1 },
    ),
  );
  expect(row(1)).toBe(undefined);
  expect((screen.getByLabelText('show silenced') as HTMLInputElement).checked).toBe(false);
  fireEvent.click(screen.getByRole('button', { name: '+1 silenced' }));
  await tick(0);
  expect(location()).toBe('/alerts?silenced=include');
  expect(requests.at(-1)?.get('silenced')).toBe('include');
  expect((screen.getByLabelText('show silenced') as HTMLInputElement).checked).toBe(true);
  expect(row(1)?.textContent).toContain('silenced');
  expect(screen.queryByRole('button', { name: '+1 silenced' })).toBe(null);
});

const silenceRoutes: Routes = {
  'GET /api/v1/alerts/2/silence': () =>
    json(200, {
      source: 'am-1',
      presets: [
        { kind: 'alert', matchers: [{ name: 'pod', value: 'api-1', is_regex: false, is_equal: true }] },
        { kind: 'app', matchers: [{ name: 'app', value: 'api', is_regex: false, is_equal: true }] },
      ],
      default_duration: '1h',
      max_duration: '168h',
    }),
  'POST /api/v1/silences/preview': () =>
    json(200, { matched: 2, unanswered_peers: 0, alerts: [], confirm_reasons: [] }),
  'POST /api/v1/silences': () => json(201, { id: 'new' }),
};

// silenceGroup is the Silence button of the header of the group titled title,
// named by it.
const silenceGroup = (title: string) =>
  within(head(title) as HTMLElement).getByRole('button', { name: `Silence ${title}` });

// groupSilence is the Silence button of the header of the group titled title,
// null when it has none.
const groupSilence = (title: string) => within(head(title)).queryByRole('button', { name: /^Silence/ });

// inShop is an alert of app api in namespace shop: the app preset needs the namespace.
const inShop = (p: Partial<Alert> & Pick<Alert, 'id'>) =>
  makeAlert({ ...p, labels: { namespace: 'shop', ...p.labels } });

// The preset is of an alert to silence, not of the newest one, silenced already.
test('Feed silences a group of one alert with the app preset', async () => {
  const items = [
    inShop({ id: 3, starts_at: '2026-12-18T14:40:00Z', silenced_by: ['s1'] }),
    inShop({ id: 2, starts_at: '2026-12-18T14:30:00Z' }),
    inShop({ id: 1 }),
  ];
  await load('/alerts', () => json(200, page(items)), silenceRoutes);
  fireEvent.click(silenceGroup('shop/api'));
  await tick(0);
  expect((screen.getByRole('radio', { name: 'this alert for the app' }) as HTMLInputElement).checked).toBe(true);
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
  expect(screen.queryByRole('dialog')).toBe(null);
});

test('Feed silences a node group with the node preset', async () => {
  const items = [
    makeAlert({ id: 2, app: '', node: 'worker-1', starts_at: '2026-12-18T14:30:00Z' }),
    makeAlert({ id: 1, app: '', node: 'worker-1' }),
  ];
  await load('/alerts', () => json(200, page(items)), {
    ...silenceRoutes,
    'GET /api/v1/alerts/2/silence': () =>
      json(200, {
        source: 'am-1',
        presets: [
          { kind: 'alert', matchers: [{ name: 'pod', value: 'api-1', is_regex: false, is_equal: true }] },
          { kind: 'node', matchers: [{ name: 'node', value: 'worker-1', is_regex: false, is_equal: true }] },
        ],
        default_duration: '1h',
        max_duration: '168h',
      }),
  });
  fireEvent.click(silenceGroup('worker-1'));
  await tick(0);
  expect((screen.getByRole('radio', { name: 'this alert on the node' }) as HTMLInputElement).checked).toBe(true);
});

// The app preset matches the namespace too: an app without one has none.
test('Feed offers no group Silence on an app group without a namespace', async () => {
  await load('/alerts', () => json(200, page([makeAlert({ id: 1 }), inShop({ id: 2, app: 'web' })])));
  expect(groupSilence('api')).toBe(null);
  expect(silenceGroup('shop/web')).toBeTruthy();
});

// A group whose firing alerts are all silenced has nothing to silence.
test('Feed offers the group Silence only on a group with alerts to silence, named by the group', async () => {
  const items = [
    inShop({ id: 1 }),
    inShop({ id: 3, silenced_by: ['s1'] }),
    resolved(2, '13:00', '13:30', { app: 'web', labels: { namespace: 'shop' } }),
    inShop({ id: 4, app: 'web', silenced_by: ['s1'] }),
    inShop({ id: 5, app: 'cart', deployment: 'cart', silenced_by: ['s1'] }),
  ];
  await load('/alerts', () => json(200, page(items)));
  expect(groupSilence('shop/api')?.getAttribute('aria-label')).toBe('Silence shop/api');
  expect(groupSilence('shop/api')?.title).toBe('Silence shop/api');
  expect(groupSilence('shop/web')).toBe(null);
  expect(groupSilence('shop/cart')).toBe(null);
});

test('Feed offers no group Silence without app or node, only the row one', async () => {
  await load('/alerts', () => json(200, page([makeAlert({ id: 2, app: '' })])));
  expect(head('no app')?.textContent).toContain('KubePodCrashLooping');
  expect(within(head('no app') as HTMLElement).queryByRole('button', { name: /^Silence/ })).toBe(null);
  expect(screen.getAllByRole('button', { name: /^Silence/ })).toHaveLength(1);
});

test('Feed names the alert and its pod, else node, else app in the Silence of a row', async () => {
  const items = [
    makeAlert({ id: 1, labels: { pod: 'api-1' }, node: 'worker-1' }),
    makeAlert({ id: 2, alertname: 'NodeNetworkDown', app: '', node: 'worker-2' }),
    makeAlert({ id: 3, alertname: 'HighErrorRate', app: 'shop' }),
  ];
  await load('/alerts?group=none', () => json(200, page(items)));
  const names = screen.getAllByRole('button', { name: /^Silence/ }).map((b) => b.getAttribute('aria-label'));
  expect(names).toEqual([
    'Silence KubePodCrashLooping api-1',
    'Silence NodeNetworkDown worker-2',
    'Silence HighErrorRate shop',
  ]);
});

test('Feed offers no Silence on a resolved or a silenced row', async () => {
  const items = [
    makeAlert({ id: 1 }),
    makeAlert({ id: 2, status: 'resolved', ends_at: '2026-12-18T14:20:00Z' }),
    makeAlert({ id: 3, silenced_by: ['s1'] }),
  ];
  await load('/alerts?group=none', () => json(200, page(items)));
  expect(within(row(1) as HTMLElement).queryByRole('button', { name: /^Silence/ })).toBeTruthy();
  expect(within(row(2) as HTMLElement).queryByRole('button', { name: /^Silence/ })).toBe(null);
  expect(within(row(3) as HTMLElement).queryByRole('button', { name: /^Silence/ })).toBe(null);
});

// The pods' alerts do not name the deployment: the snapshot does.
test('Feed silences an app group of one deployment whole, of two by its rows', async () => {
  const of = (id: number, app: string, deployment: string, alertname: string) =>
    inShop({ id, app, alertname, deployment });
  const items = [
    of(1, 'api', 'api-42', 'KubePodCrashLooping'),
    of(2, 'api', 'api-42', 'KubeDeploymentRolloutStuck'),
    of(3, 'web', 'web-1', 'KubePodCrashLooping'),
    of(4, 'web', 'web-2', 'KubeDeploymentRolloutStuck'),
  ];
  await load('/alerts', () => json(200, page(items)));
  expect(groupSilence('shop/api')?.title).toBe('Silence the deployment api-42 and its pods');
  expect(groupSilence('shop/web')).toBe(null);
});

// The app preset matches one alertname: a group of several would stay half
// silenced, so it leaves the silence to its rows.
test('Feed offers no group Silence for an app group of several alerts', async () => {
  const items = [
    inShop({ id: 1, app: 'payments' }),
    inShop({ id: 2, app: 'payments', alertname: 'HighErrorRate' }),
    inShop({ id: 3, app: 'cart' }),
    inShop({ id: 4, app: 'cart' }),
  ];
  await load('/alerts', () => json(200, page(items)));
  expect(groupSilence('shop/payments')).toBe(null);
  expect(silenceGroup('shop/cart')).toBeTruthy();
});

test('Feed offers Silence on every row in every grouping and on the header of an app group', async () => {
  const items = [
    inShop({ id: 1, app: 'payments' }),
    inShop({ id: 2, app: 'payments', starts_at: '2026-12-18T14:30:00Z' }),
    inShop({ id: 3, app: 'cart', alertname: 'HighErrorRate' }),
  ];
  await load('/alerts', () => json(200, page(items)), silenceRoutes);
  const rowSilence = (id: number) => within(row(id) as HTMLElement).getByRole('button', { name: /^Silence / });
  for (const [mode, headers] of [
    ['App', 2],
    ['Alert', 0],
    ['No grouping', 0],
  ] as const) {
    fireEvent.click(screen.getByRole('button', { name: mode }));
    expect(screen.getAllByRole('button', { name: /^Silence/ }), mode).toHaveLength(3 + headers);
    [1, 2, 3].forEach((id) => expect(rowSilence(id), `${mode} ${id}`).toBeTruthy());
  }

  fireEvent.click(rowSilence(2));
  await tick(0);
  expect((screen.getByRole('radio', { name: 'only this alert' }) as HTMLInputElement).checked).toBe(true);
});

test('Feed offers no Silence in any grouping to a user without the right', async () => {
  const items = [inShop({ id: 1, app: 'payments' }), inShop({ id: 3, app: 'cart', alertname: 'HighErrorRate' })];
  await load('/alerts', () => json(200, page(items)), cannotSilence);
  for (const mode of ['App', 'Alert', 'No grouping']) {
    fireEvent.click(screen.getByRole('button', { name: mode }));
    expect(row(1), mode).toBeTruthy();
    expect(screen.queryAllByRole('button', { name: /^Silence/ }), mode).toEqual([]);
  }
});

test('Feed asks again at once after a silence is created', async () => {
  const items = [inShop({ id: 2, starts_at: '2026-12-18T14:30:00Z' }), inShop({ id: 1 })];
  await load('/alerts', () => json(200, page(items)), silenceRoutes);
  fireEvent.click(silenceGroup('shop/api'));
  await tick(0);
  fireEvent.change(screen.getByLabelText('Comment (required)'), { target: { value: 'deploy of api' } });
  fireEvent.click(screen.getByRole('button', { name: 'Create silence' }));
  await tick(0);
  expect(screen.queryByRole('dialog')).toBe(null);
  expect(requests).toHaveLength(2);
});

test('Feed groups by the pressed one of three buttons', async () => {
  await load('/alerts', () => json(200, page([])));
  const pressed = () =>
    within(screen.getByRole('group', { name: 'Grouping:' }))
      .getAllByRole('button')
      .map((b) => [b.textContent, b.getAttribute('aria-pressed')]);
  expect(pressed()).toEqual([
    ['App', 'true'],
    ['Alert', 'false'],
    ['No grouping', 'false'],
  ]);
  fireEvent.click(screen.getByRole('button', { name: 'Alert' }));
  await tick(0);
  expect(location()).toBe('/alerts?group=alert');
  expect(pressed()).toEqual([
    ['App', 'false'],
    ['Alert', 'true'],
    ['No grouping', 'false'],
  ]);
});

test('Feed heads a group with its worst severity, a link to it, its cluster, alertnames, counts and flap', async () => {
  await initI18n('ru');
  const shop = { app: 'payments', labels: { namespace: 'shop' } };
  await load('/alerts?status=firing', () =>
    json(
      200,
      page([
        makeAlert({ id: 1, severity: 'critical', ...shop }),
        resolved(2, '13:00', '13:06', shop),
        resolved(3, '12:00', '12:10', { alertname: 'HighErrorRate', ...shop }),
        ...Array.from({ length: 10 }, (_, i) =>
          resolved(10 + i, `0${i}:00`, `0${i}:05`, {
            app: 'web',
            alertname: 'TargetDown',
            fingerprint: 'same',
            starts_24h: 10,
          }),
        ),
        makeAlert({ id: 30, app: '', node: 'worker-1' }),
      ]),
    ),
  );
  const shopHead = head('shop/payments');
  expect(within(shopHead).getByRole('link', { name: 'shop/payments' }).getAttribute('href')).toBe(
    '/alerts?cluster=prod-1&app=payments&status=firing&label.namespace=shop',
  );
  expect(shopHead.querySelector('.badge.sev-critical')?.textContent).toBe('critical');
  expect(shopHead.textContent).toContain('prod-1');
  expect(shopHead.textContent).toContain('KubePodCrashLooping x2, HighErrorRate');
  expect(shopHead.textContent).toContain('горят 1, закрылись 2');
  expect(shopHead.querySelector('.badge.notice')).toBe(null);
  expect(head('web').querySelector('.badge.notice')?.textContent).toMatch(/^флапает: 10 за 24\u00a0ч, обычно /);
  expect(within(head('worker-1')).getByRole('link', { name: 'worker-1' }).getAttribute('href')).toBe(
    '/alerts?cluster=prod-1&node=worker-1&status=firing',
  );

  fireEvent.click(screen.getByRole('button', { name: 'Алерт' }));
  expect(within(head('TargetDown')).getByRole('link', { name: 'TargetDown' }).getAttribute('href')).toBe(
    '/alerts?alertname=TargetDown&status=firing&group=alert',
  );
});

// The header tells that something in the group flaps, the row what: once, not
// at each of its starts.
test('Feed marks the newest row of a flapping alert in its group', async () => {
  const flaps = { fingerprint: 'same', starts_24h: 3 };
  await load('/alerts', () =>
    json(
      200,
      page([
        makeAlert({ id: 1, starts_at: '2026-12-18T14:50:00Z', ...flaps }),
        makeAlert({ id: 4 }),
        resolved(2, '13:00', '13:05', flaps),
        resolved(3, '12:00', '12:05', flaps),
      ]),
    ),
  );
  expect([1, 2, 3, 4].filter((id) => row(id)?.querySelector('.badge.notice'))).toEqual([1]);
});

// Without grouping no header says it.
test('Feed marks the rows of a flapping alert without grouping', async () => {
  await load('/alerts?status=firing&group=none', () =>
    json(200, page([makeAlert({ id: 1, starts_24h: 4 }), makeAlert({ id: 2, starts_24h: 2 })])),
  );
  expect(row(1)?.querySelector('.badge.notice')?.textContent).toBe('flapping: 4 in 24\u00a0h');
  expect(row(2)?.querySelector('.badge.notice')).toBe(null);
});

test('Feed keeps a reason for no target it has no words for in the title', async () => {
  await load('/alerts', () =>
    json(200, page([makeAlert({ id: 1, labels: { pod: 'api-1' }, hint: { no_target: 'boom' } })])),
  );
  const cell = row(1)?.children[4] as HTMLElement;
  expect([cell.textContent, cell.title]).toEqual(['snapshot not taken | snapshot ok', 'boom']);
});

test('Feed lists the rows of a group in a table', async () => {
  await initI18n('ru');
  await load('/alerts', () =>
    json(
      200,
      page([
        makeAlert({ id: 1, labels: { pod: 'api-1' }, hint: { pods: 1, restarts: 3, reasons: { OOMKilled: 3 } } }),
        makeAlert({ id: 2, app: '', starts_at: '2026-12-18T13:00:00Z', severity: 'critical' }),
      ]),
    ),
  );
  const table = row(1)?.closest('table') as HTMLElement;
  expect(within(table).getAllByRole('columnheader').map((h) => h.textContent || h.getAttribute('aria-label'))).toEqual(
    ['Время', 'Важность', 'Алерт', 'Объект', 'Причина', 'Статус', 'Действие'],
  );
  expect(within(table).getByRole('rowheader').textContent).toBe('KubePodCrashLooping');
  const cells = (id: number) => [...(row(id)?.children ?? [])].map((c) => c.textContent);
  expect(cells(1)).toEqual([
    '14:00',
    'warning',
    'KubePodCrashLooping',
    'api-1',
    'OOMKilled x3 | снимок ok',
    'firing',
    '', // an icon
  ]);
  // No pod, node or app: the Silence of the row names the alert alone.
  expect(within(row(2) as HTMLElement).getByRole('button').getAttribute('aria-label')).toBe(
    'Заглушить KubePodCrashLooping',
  );
});

test('Feed offers the update while paused when only the hidden silenced count changed', async () => {
  let hidden = 1;
  await load('/alerts', () => json(200, { ...page([makeAlert({ id: 1 })]), silenced_hidden: hidden }));
  fireEvent.click(screen.getByRole('button', { name: 'Pause' }));
  hidden = 2;
  await tick(15_000);
  expect(screen.getByRole('button', { name: '+1 silenced' })).toBeTruthy();
  vi.stubGlobal('scrollTo', vi.fn());
  fireEvent.click(screen.getByRole('button', { name: 'Show the update' }));
  expect(screen.getByRole('button', { name: '+2 silenced' })).toBeTruthy();
});

// Under that filter "firing" on every row says nothing; what else the status
// tells stays.
test('Feed says firing on no row when it lists the firing alerts alone', async () => {
  const items = [
    makeAlert({ id: 1 }),
    makeAlert({ id: 2, silenced_by: ['s1'] }),
    makeAlert({ id: 3, cluster: 'prod-2' }),
  ];
  const statuses = () => [1, 2, 3].map((id) => row(id)?.querySelector('.status')?.textContent);
  await load('/alerts?status=firing&group=none', () => json(200, page(items)));
  expect(statuses()).toEqual(['', 'silenced', 'state unknown']);
  cleanup();
  await load('/alerts?group=none', () => json(200, page(items)));
  expect(statuses()).toEqual(['firing', 'firingsilenced', 'firingstate unknown']);
});

test('Feed has a title, a heading for each group and a link past its filters', async () => {
  await load('/alerts', () => json(200, page([makeAlert({ id: 1 }), makeAlert({ id: 2, app: 'payments' })])));
  expect(document.title).toBe('Alerts - alertdesk');
  expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('Alerts');
  expect(screen.getAllByRole('heading', { level: 2 }).map((h) => h.textContent)).toEqual(['api', 'payments']);
  const skip = screen.getByRole('link', { name: 'Skip to the alerts' });
  // Before the filters.
  expect(skip.compareDocumentPosition(screen.getByLabelText('Cluster')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  fireEvent.click(skip);
  const list = document.activeElement;
  expect([list?.contains(row(1) ?? null), list?.contains(screen.getByLabelText('Cluster'))]).toEqual([true, false]);
  // The address stays the one of the filters.
  expect(location()).toBe('/alerts');
});
