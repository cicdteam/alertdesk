// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, render, screen } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import type { Resolution } from '../api/types';
import { App } from '../App';
import { initI18n } from '../i18n';
import { fetchStub, json, pending, signedIn } from '../test/fetchStub';

function LocationProbe() {
  const l = useLocation();
  return <output data-testid="location">{l.pathname + l.search}</output>;
}

const location = () => screen.getByTestId('location').textContent;

async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

let requests: string[] = [];

// open renders the chat link path; answer answers GET /api/v1/resolve. The
// pages it leads to never answer.
async function open(path: string, answer: () => Response) {
  requests = [];
  fetchStub({
    ...signedIn,
    'GET /api/v1/resolve': (req) => {
      requests.push(new URL(req.url).search);
      return answer();
    },
    'GET /api/v1/dashboard': pending,
    'GET /api/v1/alerts': pending,
    'GET /api/v1/alerts/7': pending,
  });
  render(
    <MemoryRouter initialEntries={[path]}>
      <App />
      <LocationProbe />
    </MemoryRouter>,
  );
  await tick(0);
}

const resolution = (r: Resolution) => () => json(200, r);

beforeEach(async () => {
  await initI18n('en');
  vi.useFakeTimers({
    now: new Date('2026-12-18T15:00:00Z'),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('Resolve opens the card of the alert with its other firings, counted up to the answer', async () => {
  await open(
    '/f/am-prod-1/0123456789abcdef?at=1766000000',
    resolution({ kind: 'alert', id: 7, more: 2, source: 'am-prod-1' }),
  );
  expect(requests).toEqual(['?source=am-prod-1&fingerprint=0123456789abcdef&at=1766000000']);
  // upto freezes the banner's firings at the count: a later firing or a
  // reload of the card adds none.
  expect(location()).toBe('/a/7?more=2&upto=2026-12-18T15%3A00%3A00.000Z');
});

test('Resolve opens the feed of a group', async () => {
  await open(
    '/f/am-prod-1?label.alertname=X&label.namespace=shop&at=1766000000',
    resolution({ kind: 'feed', source: 'am-prod-1' }),
  );
  expect(requests).toEqual(['?source=am-prod-1&at=1766000000&label.alertname=X&label.namespace=shop']);
  expect(location()).toBe('/alerts?source=am-prod-1&label.alertname=X&label.namespace=shop');
});

test('Resolve takes the plain parameters of a group link for its labels', async () => {
  await open('/f/dev?alertname=X&namespace=shop&at=100', resolution({ kind: 'feed', source: 'dev' }));
  expect(requests).toEqual(['?source=dev&at=100&label.alertname=X&label.namespace=shop']);
  expect(location()).toBe('/alerts?source=dev&label.alertname=X&label.namespace=shop');
});

test('Resolve takes label.<name> over a plain <name> and no plain fingerprint or bad name for a label', async () => {
  await open(
    '/f/dev?namespace=a&label.namespace=b&fingerprint=0123456789abcdef&bad-name=1&at=100',
    resolution({ kind: 'feed', source: 'dev' }),
  );
  expect(requests).toEqual(['?source=dev&at=100&label.namespace=b']);
  expect(location()).toBe('/alerts?source=dev&label.namespace=b');
});

test('Resolve asks again every 15 s while the alert is not received', async () => {
  let r: Resolution = { kind: 'not_yet', source: '' };
  await open('/f/am-prod-1/0123456789abcdef', () => json(200, r));
  expect(screen.getByText(/^alertdesk has not received this alert yet/)).toBeTruthy();

  r = { kind: 'alert', id: 7, source: 'am-prod-1' };
  await tick(15_000);
  expect(requests).toHaveLength(2);
  expect(location()).toBe('/a/7');
});

test('Resolve says when the alert is past the retention', async () => {
  await open('/f/am-prod-1/0123456789abcdef?at=1', resolution({ kind: 'expired', source: '' }));
  expect(screen.getByText('Deleted by the retention period')).toBeTruthy();
  await tick(15_000);
  expect(requests).toHaveLength(1);
});

test('Resolve says when the link is bad', async () => {
  await open('/f/am-prod-1/xyz', () => json(400, { error: 'invalid fingerprint' }));
  expect(screen.getByRole('alert').textContent).toBe('Bad link');
  await tick(15_000);
  expect(requests).toHaveLength(1); // the same link stays bad
});

test('Resolve takes a 400 of a proxy for a failed load, not for a bad link', async () => {
  await open('/f/am-prod-1/0123456789abcdef', () => new Response('<h1>nginx</h1>', { status: 400 }));
  expect(screen.queryByText('Bad link')).toBe(null);
  expect(screen.getByRole('button', { name: 'Try again' })).toBeTruthy();
});
