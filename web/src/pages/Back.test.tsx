// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, fireEvent, render, screen } from '@testing-library/react';
import i18n from 'i18next';
import { useEffect } from 'react';
import { MemoryRouter, useNavigate } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import type { Alert, Dashboard, Page } from '../api/types';
import { App } from '../App';
import { initI18n } from '../i18n';
import { makeAlert } from '../test/alert';
import { fetchStub, json, pending, signedIn } from '../test/fetchStub';

const now = '2026-12-18T15:00:00Z';

const dashboard: Dashboard = {
  now,
  clusters: [{ name: 'prod-1', state: 'firing', counts: { warning: 1 }, silenced: 0, inhibited: 0 }],
  apps: [],
  infra: [],
  chronic: [],
  resolved_12h: {},
  noisy_24h: [],
  broken_rules: 0,
  broken_rule_sources: [],
  truncated: false,
};

const boardRow = (i: number) => ({
  cluster: 'prod-1',
  app: `app-${i}`,
  namespace: 'shop',
  severity: 'warning',
  since: now,
  alertnames: [{ name: 'HighCPU', count: 1 }],
  alert_id: i,
});

// What the server answers now; while answers is false it does not, and once
// the session ended it is a 401.
let list: Page;
let board: Dashboard;
let answers = true;
let ended = false;
let go: (to: string | number) => void;

function Navigator() {
  const navigate = useNavigate();
  useEffect(() => {
    go = (to) => act(() => void (typeof to === 'number' ? navigate(to) : navigate(to)));
  });
  return null;
}

const page = (items: Alert[], next_cursor = ''): Page => ({
  items,
  next_cursor,
  truncated: false,
  silenced_hidden: 0,
  firing: items.filter((a) => a.status === 'firing').length,
  resolved: items.filter((a) => a.status === 'resolved').length,
});

const shows = (id: number) => screen.queryAllByRole('link').some((a) => a.getAttribute('href') === `/a/${id}`);

async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

// scrollTo stands in for the user's scrolling: jsdom lays nothing out.
function scrollTo(y: number) {
  vi.stubGlobal('scrollY', y);
  act(() => void window.dispatchEvent(new Event('scroll')));
}

async function load(path: string) {
  const later = (r: () => Response) => (ended ? json(401, { error: 'unauthenticated' }) : answers ? r() : pending());
  fetchStub({
    ...signedIn,
    'POST /api/v1/auth/logout': () => new Response(null, { status: 204 }),
    'POST /api/v1/auth/login': () => new Response(null, { status: 204 }),
    'GET /api/v1/dashboard': () => later(() => json(200, board)),
    'GET /api/v1/alerts/1': pending,
    'GET /api/v1/alerts': (req) =>
      later(() =>
        json(200, new URL(req.url).searchParams.has('cursor') ? page([makeAlert({ id: 90, status: 'resolved' })]) : list),
      ),
  });
  render(
    <MemoryRouter initialEntries={[path]}>
      <App />
      <Navigator />
    </MemoryRouter>,
  );
  await tick(0);
}

beforeEach(async () => {
  await initI18n('en');
  answers = true;
  ended = false;
  list = page([makeAlert({ id: 1 }), makeAlert({ id: 2, app: 'shop' })]);
  board = dashboard;
  vi.useFakeTimers({
    now: new Date(now),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
  vi.stubGlobal('scrollY', 0);
  vi.stubGlobal(
    'scrollTo',
    vi.fn((_x: number, y: number) => vi.stubGlobal('scrollY', y)),
  );
});

test('Back brings the feed as it was left, before the server answers', async () => {
  list = page([makeAlert({ id: 1 }), makeAlert({ id: 2, app: 'shop' })], 'c2');
  await load('/alerts');
  fireEvent.click(screen.getByRole('button', { name: /shop/, expanded: true }));
  fireEvent.click(screen.getByRole('button', { name: 'Load more resolved' }));
  await tick(0);
  scrollTo(4517);
  go('/a/1');
  vi.stubGlobal('scrollY', 0);

  answers = false;
  go(-1);
  expect(shows(1)).toBe(true);
  // The group the user closed is still closed, the loaded page still there.
  expect(screen.getByRole('button', { name: /shop/, expanded: false })).toBeTruthy();
  expect(screen.queryByRole('button', { name: 'Load more resolved' })).toBe(null);
  expect(window.scrollY).toBe(4517);
});

test('The feed opened anew starts at the top and empty', async () => {
  await load('/alerts');
  scrollTo(4517);
  go('/a/1');
  answers = false;
  vi.mocked(window.scrollTo).mockClear();
  go('/alerts');
  expect(shows(1)).toBe(false);
  expect(window.scrollTo).not.toHaveBeenCalled();
});

test('Back to a feed left at its top shows the top, however far the card was scrolled', async () => {
  await load('/alerts');
  go('/a/1');
  scrollTo(800);
  go(-1);
  expect(shows(1)).toBe(true);
  expect(window.scrollY).toBe(0);
});

test('Only the pages that keep their place turn the restoring of the browser off', async () => {
  await load('/a/1');
  go('/alerts');
  expect(history.scrollRestoration).toBe('manual');
  go(-1);
  // Back from the hash of "whole log" is the browser's to restore.
  expect(history.scrollRestoration).toBe('auto');
});

test('Back brings the rows up to date and leaves the new ones to the button', async () => {
  list = page([makeAlert({ id: 1 }), makeAlert({ id: 2, app: 'shop' }), makeAlert({ id: 3 })], 'c2');
  await load('/alerts?silenced=include&group=none');
  fireEvent.click(screen.getByRole('button', { name: 'Load more resolved' }));
  await tick(0);
  expect(screen.getByText('firing 3, resolved 0')).toBeTruthy();
  scrollTo(4517);
  go('/a/1');
  // Meanwhile 1 is silenced, 2 left the list and 4 began.
  const silenced = makeAlert({ id: 1, silenced_by: ['s1'], updated_at: '2026-12-18T15:01:00Z' });
  list = page([makeAlert({ id: 4 }), silenced, makeAlert({ id: 3 })], 'c2');
  go(-1);
  await tick(0);
  expect(screen.getAllByText('silenced')).toHaveLength(1);
  expect(shows(2)).toBe(false);
  expect(shows(3)).toBe(true);
  // The page loaded after the first is not in the answer, and stays.
  expect(shows(90)).toBe(true);
  expect(shows(4)).toBe(false);
  // The totals are of the rows shown: without 2, and without 4 until asked.
  expect(screen.getByText('firing 2, resolved 0')).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: '1 new' }));
  expect(shows(4)).toBe(true);
  expect(screen.getByText('firing 3, resolved 0')).toBeTruthy();
});

// An answer without a next page holds every resolved alert: one that is
// missing left the period, also when a later page brought it.
test('Back drops the resolved rows that left a list the answer holds whole', async () => {
  const ended = (id: number) => makeAlert({ id, status: 'resolved', fingerprint: `r${id}` });
  list = page([makeAlert({ id: 1 }), ended(2), ended(3)]);
  await load('/alerts?range=1h&group=none');
  scrollTo(4517);
  go('/a/1');
  list = page([makeAlert({ id: 1 }), ended(2)]);
  go(-1);
  await tick(0);
  expect(screen.getByText('firing 1, resolved 1')).toBeTruthy();
  expect([1, 2, 3].map(shows)).toEqual([true, true, false]);
});

test('Back drops the rows of a later page once the answer holds the whole list', async () => {
  const ended = (id: number) => makeAlert({ id, status: 'resolved', fingerprint: `r${id}` });
  list = { ...page([makeAlert({ id: 1 }), ended(2)], 'c2'), resolved: 2 };
  await load('/alerts?range=1h&group=none');
  fireEvent.click(screen.getByRole('button', { name: 'Load more resolved' }));
  await tick(0);
  expect(shows(90)).toBe(true);
  scrollTo(4517);
  go('/a/1');
  list = page([makeAlert({ id: 1 }), ended(2)]);
  go(-1);
  await tick(0);
  expect(screen.getByText('firing 1, resolved 1')).toBeTruthy();
  expect([1, 2, 90].map(shows)).toEqual([true, true, false]);
});

test('After the way back the list holds still again', async () => {
  await load('/alerts?silenced=include');
  scrollTo(4517);
  go('/a/1');
  go(-1);
  await tick(0);
  list = page([makeAlert({ id: 1, silenced_by: ['s1'], updated_at: '2026-12-18T15:01:00Z' })]);
  await tick(15_000);
  expect(shows(2)).toBe(true);
  expect(screen.getByRole('button', { name: 'Show the update' })).toBeTruthy();
});

test('Back keeps the pause and all the rows of a group', async () => {
  list = page(Array.from({ length: 7 }, (_, i) => makeAlert({ id: i + 1, fingerprint: `f${i}` })));
  await load('/alerts');
  fireEvent.click(screen.getByRole('button', { name: '2 more' }));
  fireEvent.click(screen.getByRole('button', { name: 'Pause' }));
  go('/a/1');
  list = page([]);
  go(-1);
  await tick(0);
  // Paused by hand it holds still, for the first answer too.
  for (let id = 1; id <= 7; id++) {
    expect(shows(id)).toBe(true);
  }
  expect(screen.getByRole('button', { name: 'Resume' })).toBeTruthy();
});

test('After the way back "Load more resolved" goes on from the rows shown', async () => {
  list = page([makeAlert({ id: 1 }), makeAlert({ id: 2, app: 'shop' })], 'c2');
  await load('/alerts');
  scrollTo(4517);
  go('/a/1');
  // Meanwhile more resolved, and more fire than one answer holds: that 2 is
  // missing does not tell that it left.
  list = { ...page([makeAlert({ id: 1 })], 'c3'), truncated: true };
  go(-1);
  await tick(0);
  expect(shows(2)).toBe(true);
  const fetched = vi.spyOn(globalThis, 'fetch');
  fireEvent.click(screen.getByRole('button', { name: 'Load more resolved' }));
  await tick(0);
  expect(fetched.mock.calls.map(([url]) => String(url)).join()).toContain('cursor=c2');
});

test('Back brings the dashboard as it was left, before the server answers', async () => {
  board = {
    ...dashboard,
    apps: Array.from({ length: 20 }, (_, i) => boardRow(i)) as unknown as Dashboard['apps'],
    chronic: Array.from({ length: 8 }, (_, i) => boardRow(i + 50)) as unknown as Dashboard['chronic'],
  };
  await load('/');
  fireEvent.click(screen.getByRole('button', { name: '5 more' }));
  const chronic = () => document.querySelector('details') as HTMLDetailsElement;
  chronic().open = true;
  fireEvent(chronic(), new Event('toggle'));
  scrollTo(900);
  go('/a/1');
  vi.stubGlobal('scrollY', 0);

  answers = false;
  go(-1);
  expect(screen.getByText('shop/app-19')).toBeTruthy();
  expect(chronic().open).toBe(true);
  expect(window.scrollY).toBe(900);
});

test('Back brings the dashboard after many changes of the filters', async () => {
  await load('/');
  scrollTo(900);
  go('/alerts');
  for (let i = 0; i < 6; i++) {
    fireEvent.click(screen.getByRole('button', { name: 'No grouping' }));
    fireEvent.click(screen.getByRole('button', { name: 'App' }));
  }
  answers = false;
  go(-1);
  expect(document.querySelector('.dashboard')).toBeTruthy();
  expect(window.scrollY).toBe(900);
});

test('Back brings the tables of the dashboard as they were in another language', async () => {
  board = { ...dashboard, apps: Array.from({ length: 20 }, (_, i) => boardRow(i)) as unknown as Dashboard['apps'] };
  await load('/');
  fireEvent.click(screen.getByRole('button', { name: '5 more' }));
  go('/a/1');
  await act(() => i18n.changeLanguage('ru'));
  go(-1);
  expect(screen.getByText('shop/app-19')).toBeTruthy();
});

test('A session that ended forgets the pages', async () => {
  await load('/alerts');
  go('/');
  ended = true;
  await tick(15_000);
  ended = false;
  fireEvent.change(screen.getByLabelText('Login'), { target: { value: 'viewer' } });
  fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'x' } });
  fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
  await tick(0);
  answers = false;
  go(-1);
  expect(document.querySelector('.feed')).toBeTruthy();
  expect(shows(1)).toBe(false);
});

test('Signing out forgets the pages', async () => {
  await load('/alerts');
  scrollTo(4517);
  go('/');
  fireEvent.click(screen.getByRole('button', { name: 'Log out' }));
  await tick(0);
  fireEvent.change(screen.getByLabelText('Login'), { target: { value: 'viewer' } });
  fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'x' } });
  fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
  await tick(0);
  expect(screen.getByRole('link', { name: 'Dashboard' })).toBeTruthy();
  answers = false;
  // The dashboard before the logout, then the feed.
  go(-2);
  expect(document.querySelector('.feed')).toBeTruthy();
  expect(shows(1)).toBe(false);
});
