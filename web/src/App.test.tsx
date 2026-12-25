// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { cleanup, render, screen } from '@testing-library/react';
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
