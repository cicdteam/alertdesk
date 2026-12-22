// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import i18n from 'i18next';
import { MemoryRouter } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import type { Silence, SilencesResponse } from '../api/types';
import { App } from '../App';
import { initI18n } from '../i18n';
import { cannotSilence, fetchStub, json, pending, signedIn, type Routes } from '../test/fetchStub';

const silence = (p: Partial<Silence> & Pick<Silence, 'id'>): Silence => ({
  source: 'am-prod-1',
  matchers: [
    { name: 'alertname', value: 'KubePodCrashLooping', is_regex: false, is_equal: true },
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
  matchers: [{ name: 'alertname', value: 'CPUThrottlingHigh', is_regex: false, is_equal: true }],
  starts_at: '2026-01-10T09:00:00Z',
  ends_at: '2049-01-10T09:00:00Z',
  created_by: 'bob',
  comment: 'too noisy',
  rule_disabled: true,
});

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

test('Silences puts the rules switched off apart', async () => {
  await open('/silences', { silences: [active, ruleOff], errors: [] });
  const activeList = screen.getByRole('heading', { name: 'Active' }).nextElementSibling as HTMLElement;
  expect(within(activeList).getByText('by alice')).toBeTruthy();
  expect(within(activeList).queryByText('by bob')).toBe(null);
  expect(
    within(activeList)
      .getAllByRole('listitem')
      .filter((li) => li.classList.contains('chip'))
      .map((li) => li.textContent),
  ).toEqual(['alertname=KubePodCrashLooping', 'pod=~checkout-.*', 'namespace!=kube-system', 'node!~worker-.*']);
  expect(within(activeList).getByText('ends 17:30 (in 2h 30m)')).toBeTruthy();
  // The comment is text.
  expect(within(activeList).getByText('deploy <b>x</b>')).toBeTruthy();
  expect(document.querySelector('main b')).toBe(null);

  const off = screen.getByText('Rules switched off (longer than 30 days): 1').closest('details') as HTMLDetailsElement;
  expect(off.open).toBe(false);
  expect(within(off).getByText('by bob')).toBeTruthy();
  expect(within(off).getByText('CPUThrottlingHigh', { selector: '.label-value' })).toBeTruthy();

  await tick(15_000);
  expect(calls.list).toEqual(['', '']);
});

test('Silences marks a silence that has not started', async () => {
  await open('/silences', { silences: [{ ...active, state: 'pending' }], errors: [] });
  expect(screen.getByText('pending')).toBeTruthy();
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

test('Silences filters by source', async () => {
  await open('/silences', { silences: [active, ruleOff], errors: [] });
  fireEvent.change(screen.getByLabelText('Source'), { target: { value: 'am-prod-2' } });
  await tick(0);
  expect(calls.list).toEqual(['', '?source=am-prod-2']);
});

test('Silences offers every configured source, silenced or not', async () => {
  const sources = { 'GET /api/v1/sources': () => json(200, [{ source: 'e2e' }, { source: 'dev' }]) };
  const options = () =>
    Array.from((screen.getByLabelText('Source') as HTMLSelectElement).options, (o) => o.textContent);
  await open('/silences', { silences: [{ ...active, source: 'e2e' }], errors: [] }, sources);
  expect(options()).toEqual(['all', 'dev', 'e2e']);
  cleanup();
  await open('/silences', { silences: [], errors: [] }, sources);
  expect(options()).toEqual(['all', 'dev', 'e2e']);
});

test('Silences keeps the source filter while another source loads', async () => {
  const answer: SilencesResponse = { silences: [active, ruleOff], errors: [] };
  await open('/silences', (req) => (new URL(req.url).search ? pending() : json(200, answer)));
  const select = screen.getByLabelText('Source');
  select.focus();
  fireEvent.change(select, { target: { value: 'am-prod-2' } });
  await tick(0);
  expect(calls.list).toEqual(['', '?source=am-prod-2']);
  expect(document.activeElement).toBe(select);
  expect(screen.getByRole('heading', { name: 'Silences' })).toBeTruthy();
});

test('Silences removes a silence only after the confirmation', async () => {
  await open('/silences', { silences: [active], errors: [] });
  fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
  const dialog = screen.getByRole('dialog');
  expect(
    within(dialog).getByText(
      'Remove the silence alertname=KubePodCrashLooping, pod=~checkout-.*, namespace!=kube-system, node!~worker-.*?',
    ),
  ).toBeTruthy();
  fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
  expect(screen.queryByRole('dialog')).toBe(null);
  await tick(0);
  expect(calls.deleted).toEqual([]);

  fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' }));
  await tick(0);
  expect(calls.deleted).toEqual(['/api/v1/silences/am-prod-1/0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40']);
  expect(screen.queryByRole('dialog')).toBe(null);
  expect(calls.list).toHaveLength(2); // asked again at once
});

test('Silences lists the silences without actions to a user without the right', async () => {
  await open('/silences', { silences: [active], errors: [] }, cannotSilence);
  expect(screen.getByText('by alice')).toBeTruthy();
  expect(screen.queryAllByRole('button', { name: /^(Remove|Extend|Edit)/ })).toEqual([]);
});

test('Silences says when the silence to remove is already gone', async () => {
  await open('/silences', { silences: [active], errors: [] }, {
    'DELETE /api/v1/silences/am-prod-1/0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40': () => json(404, { error: 'not found' }),
  });
  fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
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
  fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
  const dialog = screen.getByRole('dialog');
  fireEvent.click(within(dialog).getByRole('button', { name: 'Remove' }));
  await tick(0);
  expect(within(dialog).getByText('Alertmanager refused the request').title).toBe('silence not found in peer');
  expect(dialog.textContent).not.toContain('silence not found');
});

test('Silences sends one remove for a click storm', async () => {
  await open('/silences', { silences: [active], errors: [] });
  fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
  const confirm = within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' });
  // Both clicks land before a render could disable the button.
  act(() => {
    confirm.click();
    confirm.click();
  });
  await tick(0);
  expect(calls.deleted).toHaveLength(1);
});

// Either row stands for the pair.
test.each([0, 1])('Silences removes both silences of a deployment from row %i', async (row) => {
  const eq = (name: string, value: string) => ({ name, value, is_regex: false, is_equal: true });
  const id = '5d1c7e2a-3b4f-4a6e-8d9c-0f1e2a3b4c5d';
  const own = { ...active, matchers: [eq('namespace', 'shop'), eq('deployment', 'checkout')], pair_id: id };
  const pods = {
    ...active,
    id,
    matchers: [eq('namespace', 'shop'), { ...eq('pod', 'checkout-[a-z0-9]+'), is_regex: true }],
    pair_id: active.id,
  };
  const removed: string[] = [];
  const remove = (req: Request) => {
    removed.push(new URL(req.url).pathname.replace(/.*\//, ''));
    return new Response(null, { status: 204 });
  };
  await open('/silences', { silences: [own, pods], errors: [] }, {
    [`DELETE /api/v1/silences/am-prod-1/${active.id}`]: remove,
    [`DELETE /api/v1/silences/am-prod-1/${id}`]: remove,
  });
  fireEvent.click(screen.getAllByRole('button', { name: 'Remove' })[row] as HTMLElement);
  const dialog = screen.getByRole('dialog');
  expect(dialog.textContent).toContain('namespace=shop, deployment=checkout');
  expect(dialog.textContent).toContain('namespace=shop, pod=~checkout-[a-z0-9]+');
  fireEvent.click(within(dialog).getByRole('button', { name: 'Remove' }));
  await tick(0);
  expect(removed).toEqual([active.id, id]);
  expect(screen.queryByRole('dialog')).toBe(null);
  expect(calls.list).toHaveLength(2);
});
