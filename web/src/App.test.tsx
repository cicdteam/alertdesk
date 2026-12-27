// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, cleanup, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router';
import { expect, test, vi } from 'vitest';
import { App } from './App';
import { initI18n } from './i18n';
import { fetchStub, json, pending, signedIn } from './test/fetchStub';

test('App keeps the shell when a page fails to render', async () => {
  await initI18n('en');
  // React logs the error the boundary catches.
  vi.spyOn(console, 'error').mockImplementation(() => undefined);
  // A dashboard answer without its lists makes the page throw.
  fetchStub({
    ...signedIn,
    'GET /api/v1/dashboard': () => json(200, {}),
    'GET /api/v1/silences': pending,
    'GET /api/v1/sources': pending,
  });
  render(
    <MemoryRouter initialEntries={['/']}>
      <App />
    </MemoryRouter>,
  );
  expect(await screen.findByText('Could not show this page.')).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Reload the page' })).toBeTruthy();
  // Another page shows again.
  await userEvent.click(screen.getByRole('link', { name: 'Silences' }));
  expect(screen.queryByText('Could not show this page.')).toBe(null);
});

// On a phone the theme button is an icon and the language one a code, so
// each names its action in aria-label.
test('App names the header buttons by their action', async () => {
  await initI18n('ru');
  document.documentElement.dataset.theme = 'light';
  fetchStub({ ...signedIn, 'GET /api/v1/dashboard': pending, 'GET /api/v1/silences': pending });
  render(
    <MemoryRouter initialEntries={['/']}>
      <App />
    </MemoryRouter>,
  );
  const theme = await screen.findByRole('button', { name: 'Тёмная тема' });
  expect(theme.getAttribute('aria-label')).toBe('Тёмная тема');
  expect(theme.querySelector('svg')?.getAttribute('aria-hidden')).toBe('true');
  const lang = screen.getByRole('button', { name: 'English' });
  expect([lang.getAttribute('aria-label'), lang.getAttribute('lang')]).toEqual(['English', 'en']);
  expect(lang.querySelector('.narrow-only')?.textContent).toBe('EN');
  await userEvent.click(theme);
  expect(screen.getByRole('button', { name: 'Светлая тема' }).getAttribute('aria-label')).toBe('Светлая тема');
});

// The header links to the source code; the link is an icon, so it carries
// its name in aria-label and opens in a new tab without the opener.
test('App links to the source code on GitHub', async () => {
  await initI18n('ru');
  fetchStub({ ...signedIn, 'GET /api/v1/dashboard': pending });
  render(
    <MemoryRouter initialEntries={['/']}>
      <App />
    </MemoryRouter>,
  );
  const link = await screen.findByRole('link', { name: 'Исходный код на GitHub' });
  expect([link.getAttribute('href'), link.getAttribute('target'), link.getAttribute('rel')]).toEqual([
    'https://github.com/cicdteam/alertdesk',
    '_blank',
    'noopener noreferrer',
  ]);
  expect(link.querySelector('svg')?.getAttribute('aria-hidden')).toBe('true');
});

// A release links to its page, a build between releases names its commit.
test('App tells its version beside the GitHub mark', async () => {
  await initI18n('ru');
  const cases: [string, string | undefined][] = [
    ['0.3.1', 'https://github.com/cicdteam/alertdesk/releases/tag/v0.3.1'],
    ['v0.4.0-rc.1', 'https://github.com/cicdteam/alertdesk/releases/tag/v0.4.0-rc.1'],
    ['v0.3.1-4-g6cd2f50', undefined],
    ['v0.3.1-dirty', undefined],
    ['dev', undefined],
  ];
  for (const [version, href] of cases) {
    fetchStub({
      ...signedIn,
      'GET /api/v1/settings': () => json(200, { severity_order: [], version }),
      'GET /api/v1/dashboard': pending,
    });
    render(
      <MemoryRouter initialEntries={['/']}>
        <App />
      </MemoryRouter>,
    );
    const el = await screen.findByText(version);
    expect([version, el.getAttribute('href') ?? undefined, el.title]).toEqual([version, href, `Версия ${version}`]);
    cleanup();
  }
});

const lost = (...names: string[]) => names.map((c) => ({ source: `am-${c}`, clusters: [c], stale: true }));
const silent = (...names: string[]) => names.map((c) => ({ source: `am-${c}`, clusters: [c], silent: [c] }));
const heard = (...names: string[]) => names.map((c) => ({ source: `am-${c}`, clusters: [c] }));

// One short notice, however many clusters are lost.
test('App tells the clusters it has lost on every page but the dashboard', async () => {
  await initI18n('ru');
  const cases: [string, unknown[], string | undefined, string | undefined, string | undefined][] = [
    ['none', heard('a', 'b'), undefined, undefined, undefined],
    ['no source', [], undefined, undefined, undefined],
    ['one', [...heard('a', 'b'), ...lost('c')], 'Нет связи: c', 'Нет связи: 1', 'c'],
    ['two', [...heard('a'), ...lost('c', 'b')], 'Нет связи: 2 из 3 кластеров', 'Нет связи: 2', 'b, c'],
    ['all', lost('a', 'b'), 'Нет связи со всеми кластерами', 'Нет связи: 2', 'a, b'],
    ['the only one', lost('a'), 'Нет связи: a', 'Нет связи: 1', 'a'],
    // As on the dashboard, one lost source of a cluster is enough.
    ['one source of two', [...lost('a'), ...heard('a', 'b')], 'Нет связи: a', 'Нет связи: 1', 'a'],
    ['one silent', [...heard('a'), ...silent('b')], 'Нет heartbeat: b', 'Нет heartbeat: 1', 'b'],
    ['two silent', [...heard('a'), ...silent('c', 'b')], 'Нет heartbeat: 2 из 3 кластеров', 'Нет heartbeat: 2', 'b, c'],
    ['all silent', silent('a', 'b'), 'Нет heartbeat ни от одного кластера', 'Нет heartbeat: 2', 'a, b'],
    [
      'lost and silent',
      [...heard('a'), ...lost('b'), ...silent('d', 'c')],
      'Нет связи: 1, нет heartbeat: 2',
      'Нет связи: 1, нет heartbeat: 2',
      'Нет связи: b\nНет heartbeat: c, d',
    ],
    // A cluster is told once, as the tile does: no data comes first.
    ['lost through one source, silent in another', [...lost('a'), ...silent('a'), ...heard('b')], 'Нет связи: a', 'Нет связи: 1', 'a'],
  ];
  for (const [name, sources, wide, narrow, title] of cases) {
    fetchStub({ ...signedIn, 'GET /api/v1/silences': pending, 'GET /api/v1/sources': () => json(200, sources) });
    render(
      <MemoryRouter initialEntries={['/silences']}>
        <App />
      </MemoryRouter>,
    );
    await screen.findByRole('link', { name: 'Дашборд' });
    await act(() => new Promise((r) => setTimeout(r, 0)));
    const link = document.querySelector('header .lost');
    expect([
      name,
      link?.querySelector('.wide-only')?.textContent,
      link?.querySelector('.narrow-only')?.textContent,
      link?.getAttribute('title') ?? undefined,
      link?.getAttribute('href') ?? undefined,
      link?.getAttribute('aria-label') ?? undefined,
    ]).toEqual([name, wide, narrow, title, wide && '/', wide]);
    cleanup();
  }
});

test('App leaves the lost clusters to the tiles on the dashboard', async () => {
  await initI18n('ru');
  fetchStub({
    ...signedIn,
    'GET /api/v1/dashboard': pending,
    'GET /api/v1/silences': pending,
    'GET /api/v1/sources': () => json(200, lost('a')),
  });
  render(
    <MemoryRouter initialEntries={['/silences']}>
      <App />
    </MemoryRouter>,
  );
  await userEvent.click(await screen.findByRole('link', { name: 'Нет связи: a' }));
  expect(screen.queryByRole('link', { name: 'Нет связи: a' })).toBe(null);
});

// A lost page says so and leads home.
test('App shows a missing page and links to the dashboard', async () => {
  await initI18n('en');
  fetchStub({ ...signedIn });
  render(
    <MemoryRouter initialEntries={['/nope']}>
      <App />
    </MemoryRouter>,
  );
  expect(await screen.findByRole('heading', { level: 1, name: 'Page not found' })).toBeTruthy();
  expect(screen.getByRole('link', { name: 'To the dashboard' }).getAttribute('href')).toBe('/');
});
