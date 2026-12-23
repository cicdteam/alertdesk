// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import i18n from 'i18next';
import { MemoryRouter, useLocation } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import type { Silence, SilencesResponse } from '../api/types';
import { App } from '../App';
import { initI18n } from '../i18n';
import { cannotSilence, fetchStub, json, pending, signedIn, type Routes } from '../test/fetchStub';

const eq = (name: string, value: string) => ({ name, value, is_regex: false, is_equal: true });

const silence = (p: Partial<Silence> & Pick<Silence, 'id'>): Silence => ({
  source: 'am-prod-1',
  cluster: 'prod-1',
  matchers: [
    eq('alertname', 'KubePodCrashLooping'),
    { name: 'pod', value: 'checkout-.*', is_regex: true, is_equal: true },
    { name: 'namespace', value: 'kube-system', is_regex: false, is_equal: false },
    { name: 'node', value: 'worker-.*', is_regex: true, is_equal: false },
  ],
  starts_at: '2026-12-18T14:00:00Z',
  ends_at: '2026-12-18T17:30:00Z',
  created_by: 'alice',
  comment: 'deploy <b>x</b>',
  state: 'active',
  ...p,
});

const active = silence({ id: '0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40' });
const ruleOff = silence({
  id: '5d1c7e2a-3b4f-4a6e-8d9c-0f1e2a3b4c5d',
  source: 'am-prod-2',
  cluster: 'prod-2',
  matchers: [eq('alertname', 'CPUThrottlingHigh')],
  starts_at: '2026-01-10T09:00:00Z',
  ends_at: '2049-01-10T09:00:00Z',
  created_by: 'bob',
  comment: 'too noisy',
  rule_disabled: true,
});

// The two silences of a deployment.
const podsID = '7e2b9a10-1111-4222-8333-444455556666';
const own = silence({
  id: active.id,
  matchers: [eq('namespace', 'shop'), eq('deployment', 'checkout')],
  pair_id: podsID,
});
const pods = silence({
  id: podsID,
  matchers: [eq('namespace', 'shop'), { ...eq('pod', 'checkout-[a-z0-9]+'), is_regex: true }],
  pair_id: active.id,
});

const sources = {
  'GET /api/v1/sources': () =>
    json(200, [
      { source: 'am-prod-1', clusters: ['prod-1'] },
      { source: 'am-prod-2', clusters: ['prod-2'] },
      { source: 'am-dev', clusters: ['dev-1', 'dev-2'] },
    ]),
};

// rows is the text of each cell of each row of the tables: [table][row][cell].
const rows = () =>
  screen
    .getAllByRole('table')
    .map((table) =>
      Array.from(table.querySelectorAll('tbody tr'), (tr) => Array.from(tr.children, (c) => c.textContent)),
    );

const clusterButtons = () => within(screen.getByRole('group', { name: 'Cluster' })).getAllByRole('button');

function Search() {
  return <output data-testid="search">{useLocation().search}</output>;
}

const search = () => screen.getByTestId('search').textContent;

async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

let calls: { list: string[]; deleted: string[] };

// open renders the silences page; the list answers answer, or with it.
async function open(
  path: string,
  answer: SilencesResponse | ((req: Request) => Response | Promise<Response>),
  routes?: Routes,
) {
  calls = { list: [], deleted: [] };
  fetchStub({
    ...signedIn,
    'GET /api/v1/silences': (req) => {
      calls.list.push(new URL(req.url).search);
      return typeof answer === 'function' ? answer(req) : json(200, answer);
    },
    'GET /api/v1/sources': () => json(200, []),
    'DELETE /api/v1/silences/am-prod-1/0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40': (req) => {
      calls.deleted.push(new URL(req.url).pathname);
      return new Response(null, { status: 204 });
    },
    ...routes,
  });
  render(
    <MemoryRouter initialEntries={[path]}>
      <App />
      <Search />
    </MemoryRouter>,
  );
  await tick(0);
}

beforeEach(async () => {
  await initI18n('en');
  vi.useFakeTimers({
    now: new Date('2026-12-18T15:00:00Z'),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('Silences puts the rules switched off apart, in a table of the same columns', async () => {
  await open('/silences', { silences: [active, ruleOff], errors: [] });
  const [first, off] = screen.getAllByRole('table') as [HTMLElement, HTMLElement];
  for (const table of [first, off]) {
    expect(within(table).getAllByRole('columnheader').map((h) => h.textContent || h.ariaLabel)).toEqual([
      'Cluster',
      'What is silenced',
      'Comment',
      'Author',
      'Ends',
      'Action',
    ]);
  }
  const row = within(first).getByRole('rowheader', { name: /^KubePodCrashLooping, pod=~checkout/ });
  expect(row.textContent).toContain('Conditions: 4');
  const [cells] = rows()[0] ?? [];
  // The comment is text.
  expect(cells?.[0]).toBe('prod-1');
  expect(cells?.slice(2)).toEqual(['deploy <b>x</b>', 'alice 14:00', '2h 30m leftuntil 17:30', 'ExtendRemove']);
  expect(document.querySelector('main td b b')).toBe(null);

  expect(off.getAttribute('aria-labelledby')).toBe(
    screen.getByRole('heading', { name: 'Longer than 30\u00a0days: the rules are in effect switched off' }).id,
  );
  expect(within(off).getByRole('rowheader', { name: /^CPUThrottlingHigh/ })).toBeTruthy();
  expect(off.closest('details')).toBe(null);
  expect(screen.getByText('2 silences')).toBeTruthy();
  // The sources are not known here: the clusters are those of the silences.
  expect(clusterButtons().map((b) => b.textContent)).toEqual(['All clusters 2', 'prod-1 1', 'prod-2 1']);

  await tick(15_000);
  expect(calls.list).toEqual(['', '']);
});

test('Silences links to the alerts that a silence, or both of a deployment, mute now', async () => {
  await open('/silences', {
    silences: [{ ...own, muted: 2 }, { ...pods, muted: 2 }, { ...active, id: '1', muted: 0 }, { ...active, id: '2' }],
    errors: [],
  });
  const link = screen.getByRole('link', { name: '2 alerts muted' });
  expect(link.getAttribute('href')).toBe(
    `/alerts?source=am-prod-1&silence=${own.id}&silence=${podsID}&status=firing&silenced=include`,
  );
  const said = screen.getAllByRole('rowheader').map((h) => /\d+ alerts? muted|mutes nothing now/.exec(h.textContent)?.[0]);
  expect(said).toEqual(['2 alerts muted', 'mutes nothing now', undefined]);
  expect(screen.queryByRole('link', { name: 'mutes nothing now' })).toBe(null);
});

test('Silences lists the conditions of a silence on demand', async () => {
  await open('/silences', { silences: [active], errors: [] });
  const details = screen.getByText('Conditions: 4').closest('details') as HTMLDetailsElement;
  expect(details.open).toBe(false);
  expect(within(details).getAllByRole('listitem', { hidden: true }).map((li) => li.textContent)).toEqual([
    'alertname=KubePodCrashLooping',
    'pod=~checkout-.*',
    'namespace!=kube-system',
    'node!~worker-.*',
  ]);
});

test('Silences says when a silence that has not started will', async () => {
  await open('/silences', {
    silences: [
      { ...active, state: 'pending', starts_at: '2026-12-18T16:00:00Z' },
      { ...ruleOff, rule_disabled: undefined, state: 'pending', starts_at: '2026-12-19T03:00:00Z', ends_at: '2026-12-19T05:00:00Z' },
    ],
    errors: [],
  });
  expect(rows()[0]?.map((r) => r[4])).toEqual([
    'starts at 16:00until 17:30',
    'starts Dec 19, 03:00until Dec 19, 05:00',
  ]);
  // Under the author stands since when it mutes: a start to come is no such time.
  expect(rows()[0]?.map((r) => r[3])).toEqual(['alice', 'bob']);
  // An update starts at once: extended, it would mute from now.
});

test('Silences tells a silence of years in years', async () => {
  const ends = ['2026-12-28T17:00:00Z', '2028-06-20T00:00:00Z', '2049-01-10T09:00:00Z'];
  await open('/silences', { silences: ends.map((ends_at, i) => ({ ...active, id: String(i), ends_at })), errors: [] });
  expect(rows()[0]?.map((r) => r[4])).toEqual([
    '10d 2h leftuntil Dec 28, 17:00',
    '1.5\u00a0years leftuntil Jun 20, 2028, 00:00',
    '22\u00a0years leftuntil Jan 10, 2049, 09:00',
  ]);
});

test.each(['', '-', ' ... '])('Silences says that a comment of %j is none', async (comment) => {
  await open('/silences', { silences: [{ ...active, comment }], errors: [] });
  expect(rows()[0]?.[0]?.[2]).toBe('not given');
});

test('Silences tells which sources did not answer', async () => {
  await open('/silences', {
    silences: [active],
    errors: [
      { source: 'am-prod-2', error: 'alertmanager_unavailable' },
      { source: 'am-prod-3', error: 'alertmanager', detail: 'bad request' },
      // It answered, so it is available.
      { source: 'am-prod-4', error: 'alertmanager' },
      { source: 'am-prod-5', error: 'internal error' },
    ],
  });
  expect(screen.getByText('am-prod-2: Alertmanager is unavailable')).toBeTruthy();
  expect(screen.getByText('am-prod-3: bad request')).toBeTruthy();
  expect(screen.getByText('am-prod-4: Alertmanager refused the request')).toBeTruthy();
  expect(screen.getByText('am-prod-5: The request failed.')).toBeTruthy();
});

test('Silences claims no silences only when every source answered', async () => {
  await open('/silences', { silences: [], errors: [] });
  expect(screen.getByText('No active silences')).toBeTruthy();
  cleanup();
  await open('/silences', { silences: [], errors: [{ source: 'am-prod-2', error: 'alertmanager_unavailable' }] });
  expect(screen.queryByText('No active silences')).toBe(null);
  cleanup();
  await open('/silences', () => json(500, { error: 'internal error' }));
  expect(screen.getByRole('alert').textContent).toBe('Could not load the data.');
  expect(screen.queryByText('No active silences')).toBe(null);
});

// In Russian the page is what is silenced now, and the silence dialog
// names it by the same word.
test('Silences is Заглушено in Russian', async () => {
  await initI18n('ru');
  await open('/silences', { silences: [active], errors: [] });
  expect(screen.getByRole('heading', { level: 1, name: 'Заглушено' })).toBeTruthy();
  expect(document.title).toBe('Заглушено - alertdesk');
  expect(i18n.t('silence.mayExist')).toContain('«Заглушено»');
});

test('Silences counts the silences of each cluster, silenced or not, and filters here', async () => {
  await open('/silences', { silences: [own, pods, ruleOff], errors: [] }, sources);
  expect(clusterButtons().map((b) => b.textContent)).toEqual([
    'All clusters 2',
    'dev-1 0',
    'dev-2 0',
    'prod-1 1',
    'prod-2 1',
  ]);
  const pressed = () => clusterButtons().filter((b) => b.ariaPressed === 'true').map((b) => b.textContent);
  expect(pressed()).toEqual(['All clusters 2']);

  const button = screen.getByRole('button', { name: 'prod-2 1' });
  button.focus();
  fireEvent.click(button);
  await tick(0);
  expect(search()).toBe('?cluster=prod-2');
  expect(pressed()).toEqual(['prod-2 1']);
  expect(document.activeElement).toBe(button);
  expect(rows().map((t) => t.map((r) => r[0]))).toEqual([['prod-2']]);
  expect(screen.getByText('1 silence')).toBeTruthy();

  fireEvent.click(screen.getByRole('button', { name: 'dev-1 0' }));
  await tick(0);
  expect(screen.queryByRole('table')).toBe(null);
  expect(screen.getByText('No active silences')).toBeTruthy();

  fireEvent.click(screen.getByRole('button', { name: 'All clusters 2' }));
  await tick(0);
  expect(search()).toBe('');
  expect(rows()).toHaveLength(2);
  expect(calls.list).toEqual(['']);
});

test('Silences opens on the cluster of its address, a cluster not known too', async () => {
  await open('/silences?cluster=gone', { silences: [active], errors: [] }, sources);
  expect(screen.getByRole('button', { name: 'gone 0' }).ariaPressed).toBe('true');
  expect(screen.queryByRole('table')).toBe(null);
});

// A link of before the clusters: more than it asked for, never less.
test('Silences shows every silence for an address with ?source=', async () => {
  await open('/silences?source=am-prod-2', { silences: [active, ruleOff], errors: [] }, sources);
  expect(rows()).toHaveLength(2);
  expect(calls.list).toEqual(['']);
});

// It mutes in every cluster of its source, so it is one of the silences of each.
test('Silences shows a silence of a whole source in each of its clusters', async () => {
  const whole = { ...active, source: 'am-dev', cluster: undefined };
  await open('/silences', { silences: [whole], errors: [] }, sources);
  expect(clusterButtons().map((b) => b.textContent)).toEqual([
    'All clusters 1',
    'dev-1 1',
    'dev-2 1',
    'prod-1 0',
    'prod-2 0',
  ]);
  fireEvent.click(screen.getByRole('button', { name: 'dev-2 1' }));
  await tick(0);
  expect(rows()[0]?.[0]?.[0]).toBe('am-dev source');
});

// Until the clusters of its source are known it may be of any.
test('Silences keeps a silence of a whole source while its clusters are not known', async () => {
  await open('/silences?cluster=dev-1', { silences: [{ ...active, source: 'am-dev', cluster: undefined }], errors: [] });
  expect(rows()[0]).toHaveLength(1);
});

test('Silences does not count what a source that failed may have', async () => {
  await open(
    '/silences',
    {
      silences: [active, { ...ruleOff, source: 'am-prod-1' }],
      errors: ['am-prod-2', 'am-dev'].map((source) => ({ source, error: 'internal error' })),
    },
    sources,
  );
  expect(clusterButtons().map((b) => b.textContent)).toEqual([
    'All clusters 2+?',
    'dev-1 ?',
    'dev-2 ?',
    'prod-1 1',
    'prod-2 1+?',
  ]);
  expect(screen.queryByText('2 silences')).toBe(null);
});

test('Silences keeps its heading and the clusters while the silences load', async () => {
  await open('/silences', pending, sources);
  expect(screen.getByRole('heading', { name: 'Silences' })).toBeTruthy();
  expect(clusterButtons().map((b) => b.textContent)).toEqual(['All clusters', 'dev-1', 'dev-2', 'prod-1', 'prod-2']);
});

test('Silences removes a silence only after the confirmation', async () => {
  await open('/silences', { silences: [active], errors: [] });
  fireEvent.click(screen.getByRole('button', { name: /^Remove: / }));
  const dialog = screen.getByRole('dialog');
  expect(dialog.querySelector('p')?.textContent).toBe(
    'Remove the silence alertname=KubePodCrashLooping, pod=~checkout-.*, namespace!=kube-system, node!~worker-.*?\n\nCluster: prod-1',
  );
  fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
  expect(screen.queryByRole('dialog')).toBe(null);
  await tick(0);
  expect(calls.deleted).toEqual([]);

  fireEvent.click(screen.getByRole('button', { name: /^Remove: / }));
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' }));
  await tick(0);
  expect(calls.deleted).toEqual(['/api/v1/silences/am-prod-1/0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40']);
  expect(screen.queryByRole('dialog')).toBe(null);
  expect(calls.list).toHaveLength(2); // asked again at once
});

// extending answers the extension of the silence id with answer(id) and keeps
// what was asked for in sent.
const sent: { id: string; ends_at: string }[] = [];
const extending = (answer: (id: string) => Response): Routes => ({
  'POST /api/v1/silences/preview': () =>
    json(200, { matched: 3, unanswered_peers: 0, alerts: [], confirm_reasons: [] }),
  'POST /api/v1/silences': async (req) => {
    const body = (await req.json()) as (typeof sent)[number];
    sent.push(body);
    return answer(body.id);
  },
});
const click = async (name: RegExp | string) => {
  const button = screen.getByRole('button', { name });
  button.focus();
  fireEvent.click(button);
  await tick(0);
};

// Edited in Alertmanager while the dialog is open, a silence may keep its id and
// end later. What alertdesk extends has a new id: the row is another one, in
// another place.
test.each<[string, Silence[]]>([
  ['a silence', [active]],
  ['both silences of a deployment', [own, pods]],
])('Silences extends %s and keeps the focus on its row', async (_, silences) => {
  sent.length = 0;
  const other = { ...active, id: '1', matchers: [eq('alertname', 'Other')], ends_at: '2026-12-18T18:00:00Z' };
  let ends_at = active.ends_at;
  const list = () => {
    const extended = silences.map((s) => ({
      ...s,
      id: `new-${s.id}`,
      pair_id: s.pair_id && `new-${s.pair_id}`,
      ends_at: '2026-12-18T18:45:00Z',
    }));
    const before = silences.map((s) => (s === silences.at(-1) ? { ...s, ends_at } : s));
    return json(200, { silences: sent.length ? [other, ...extended] : [...before, other], errors: [] });
  };
  await open('/silences', list, extending((id) => json(201, { id: `new-${id}` })));
  const name = screen.getAllByRole('button', { name: /^Extend: / })[0]?.ariaLabel ?? '';
  await click(name);
  ends_at = '2026-12-18T17:45:00Z';
  await tick(15_000);
  await click('Extend');
  expect(sent.map((x) => [x.id, x.ends_at])).toEqual(silences.map((s) => [s.id, '2026-12-18T18:45:00.000Z']));
  expect(screen.queryByRole('dialog')).toBe(null);
  expect(rows()[0]?.map((r) => r[4])).toEqual(['2h 59m leftuntil 18:00', '3h 44m leftuntil 18:45']);
  expect(document.activeElement).toBe(screen.getByRole('button', { name }));
});

test('Silences extends only what can end later and says why not the rest', async () => {
  const ending = (id: string, ends_at: string) => ({ ...active, id, ends_at });
  await open(
    '/silences',
    {
      silences: [
        ending('1', '2026-12-18T18:58:00Z'),
        // No whole minute is left before the longest end.
        ending('2', '2026-12-18T18:59:30Z'),
        ending('3', '2026-12-18T21:00:00Z'),
        own,
        { ...pods, ends_at: '2026-12-18T21:00:00Z' },
        { ...ending('4', '2026-12-18T18:00:00Z'), state: 'pending' },
      ],
      errors: [],
    },
    { 'GET /api/v1/settings': () => json(200, { severity_order: [], max_silence: '3h59m' }) },
  );
  const over = 'Extendover 3h 59m alreadyRemove';
  expect(rows()[0]?.map((r) => r[5])).toEqual(['ExtendRemove', over, over, over, 'Extendnot started yetRemove']);
  const buttons = screen.getAllByRole<HTMLButtonElement>('button', { name: /^Extend: / });
  expect(buttons.map((b) => b.disabled)).toEqual([false, true, true, true, true]);
});

// The link to this very page is not dead: it shows what became of the silence.
test('Silences closes a dialog not confirmed by its link and lists the silences again', async () => {
  await open('/silences', { silences: [active], errors: [] }, extending(() => json(503, { may_exist: true })));
  await click(/^Extend: /);
  await click('Extend');
  expect(calls.list).toHaveLength(1);
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('link', { name: 'Silences' }));
  await tick(0);
  expect(screen.queryByRole('dialog')).toBe(null);
  expect(calls.list).toHaveLength(2);
});

// Rows look alike: the button says which silence it removes, where and whose,
// by the title of its row, which tells it from one in the other table too.
test('Silences names on its buttons what they extend and remove', async () => {
  const info = { ...ruleOff, id: '1', rule_disabled: undefined, matchers: [...ruleOff.matchers, eq('severity', 'info')] };
  await open('/silences', { silences: [own, pods, info, ruleOff], errors: [] });
  expect(Array.from(document.querySelectorAll('th .title'), (e) => e.textContent)).toEqual([
    'Deployment shop/checkout and its pods',
    'CPUThrottlingHigh, severity=info',
    'CPUThrottlingHigh',
  ]);
  expect(screen.getAllByRole('button', { name: /^(Extend|Remove): / }).map((b) => b.ariaLabel)).toEqual([
    'Extend: Deployment shop/checkout and its pods (prod-1, alice)',
    'Remove: Deployment shop/checkout and its pods (prod-1, alice)',
    'Extend: CPUThrottlingHigh, severity=info (prod-2, bob)',
    'Remove: CPUThrottlingHigh, severity=info (prod-2, bob)',
    'Extend: CPUThrottlingHigh (prod-2, bob)',
    'Remove: CPUThrottlingHigh (prod-2, bob)',
  ]);
});

test('Silences lists the silences without actions to a user without the right', async () => {
  await open('/silences', { silences: [active], errors: [] }, cannotSilence);
  expect(rows()[0]?.[0]).toHaveLength(5);
  expect(screen.queryByRole('columnheader', { name: 'Action' })).toBe(null);
  expect(screen.queryAllByRole('button', { name: /^(Remove|Extend|Edit)/ })).toEqual([]);
});

test('Silences says when the silence to remove is already gone', async () => {
  await open('/silences', { silences: [active], errors: [] }, {
    'DELETE /api/v1/silences/am-prod-1/0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40': () => json(404, { error: 'not found' }),
  });
  fireEvent.click(screen.getByRole('button', { name: /^Remove: / }));
  const dialog = screen.getByRole('dialog');
  fireEvent.click(within(dialog).getByRole('button', { name: 'Remove' }));
  await tick(0);
  expect(within(dialog).getByText('The silence is already gone.')).toBeTruthy();
});

test('Silences says Alertmanager refused a remove, its own words in the title', async () => {
  await open('/silences', { silences: [active], errors: [] }, {
    'DELETE /api/v1/silences/am-prod-1/0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40': () =>
      json(502, { error: 'alertmanager', detail: 'silence not found in peer' }),
  });
  fireEvent.click(screen.getByRole('button', { name: /^Remove: / }));
  const dialog = screen.getByRole('dialog');
  fireEvent.click(within(dialog).getByRole('button', { name: 'Remove' }));
  await tick(0);
  expect(within(dialog).getByText('Alertmanager refused the request').title).toBe('silence not found in peer');
  expect(dialog.textContent).not.toContain('silence not found');
});

test('Silences sends one remove for a click storm', async () => {
  await open('/silences', { silences: [active], errors: [] });
  fireEvent.click(screen.getByRole('button', { name: /^Remove: / }));
  const confirm = within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' });
  // Both clicks land before a render could disable the button.
  act(() => {
    confirm.click();
    confirm.click();
  });
  await tick(0);
  expect(calls.deleted).toHaveLength(1);
});

// The silence of the pods ends first here: the list has it first.
test.each([
  ['the deployment first', [own, pods]],
  ['its pods first', [pods, own]],
])('Silences shows and removes both silences of a deployment as one, %s', async (_, silences) => {
  const removed: string[] = [];
  const remove = (req: Request) => {
    removed.push(new URL(req.url).pathname.replace(/.*\//, ''));
    return new Response(null, { status: 204 });
  };
  await open('/silences', () => json(200, { silences: removed.length ? [] : silences, errors: [] }), {
    [`DELETE /api/v1/silences/am-prod-1/${own.id}`]: remove,
    [`DELETE /api/v1/silences/am-prod-1/${pods.id}`]: remove,
  });
  expect(rows()[0]).toHaveLength(1);
  expect(screen.getByText('1 silence')).toBeTruthy();
  const details = screen.getByText('Conditions: 4').closest('details') as HTMLElement;
  expect(Array.from(details.children, (c) => c.textContent)).toEqual([
    'Conditions: 4',
    'The silence of the deployment:',
    'namespace=shopdeployment=checkout',
    'The silence of its pods:',
    'namespace=shoppod=~checkout-[a-z0-9]+',
  ]);

  await click(/^Remove: /);
  const dialog = screen.getByRole('dialog');
  expect(dialog.textContent).toContain('namespace=shop, deployment=checkout');
  expect(dialog.textContent).toContain('namespace=shop, pod=~checkout-[a-z0-9]+');
  fireEvent.click(within(dialog).getByRole('button', { name: 'Remove' }));
  await tick(0);
  expect(removed).toEqual([own.id, pods.id]);
  expect(screen.queryByRole('dialog')).toBe(null);
  expect(calls.list).toHaveLength(2);
  // The button that had the focus is gone.
  expect(document.activeElement).toBe(screen.getByRole('main'));
});

test('Silences shows a silence whose other half is missing alone', async () => {
  await open('/silences', { silences: [pods], errors: [] });
  expect(screen.getByRole('rowheader', { name: /^Namespace shop, pod=~checkout-/ })).toBeTruthy();
  expect(screen.getByText('Conditions: 2')).toBeTruthy();
});

// Made one after the other the two end within a second of each other; extended
// by half, they do not.
test('Silences tells both ends of a deployment when they differ', async () => {
  const later = (s: Silence, ends_at: string) => ({ ...s, ends_at });
  await open('/silences', { silences: [own, later(pods, '2026-12-18T17:30:01Z')], errors: [] });
  expect(rows()[0]?.[0]?.[4]).toBe('2h 30m leftuntil 17:30');
  cleanup();
  await open('/silences', { silences: [own, later(pods, '2026-12-18T19:00:00Z')], errors: [] });
  expect(rows()[0]?.[0]?.[4]).toBe('2h 30m leftuntil 17:30pods until 19:00');
  cleanup();
  await open('/silences', { silences: [pods, later(own, '2026-12-18T19:00:00Z')], errors: [] });
  expect(rows()[0]?.[0]?.[4]).toBe('2h 30m leftuntil 17:30deployment until 19:00');
});

// While one of the two still ends within 30 days, its alerts are not off.
test('Silences puts a deployment with the rules switched off when both of its silences are', async () => {
  await open('/silences', { silences: [own, { ...pods, ends_at: '2049-01-10T09:00:00Z', rule_disabled: true }], errors: [] });
  expect(screen.queryByRole('heading', { level: 2 })).toBe(null);
  cleanup();
  const off = { ends_at: '2049-01-10T09:00:00Z', rule_disabled: true };
  await open('/silences', { silences: [{ ...own, ...off }, { ...pods, ...off }], errors: [] });
  expect(screen.getByRole('heading', { level: 2 })).toBeTruthy();
});
