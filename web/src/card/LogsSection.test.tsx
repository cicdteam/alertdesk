// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, expect, test, vi } from 'vitest';
import type { LogsResponse, LogsResult } from '../api/types';
import { initI18n } from '../i18n';
import { fetchStub, json } from '../test/fetchStub';
import { LogsSection } from './LogsSection';

const kibana = 'https://kibana.example.com/app/discover#/?_g=(time:(from:now-1h))';

const window = { from: '2026-12-18T14:38:00Z', to: '2026-12-18T14:53:00Z' };

const result = (p: Partial<LogsResult> = {}): LogsResult => ({
  lines: [
    { time: '2026-12-18T14:47:59Z', level: 'error', pod: 'checkout-1', message: 'out of memory:\n<b>heap</b>' },
    { time: '2026-12-18T14:48:01Z', level: 'error', pod: 'checkout-2', message: 'connection reset' },
  ],
  total: 2,
  total_exact: true,
  level_filtered: false,
  request: { query: { bool: { filter: [{ term: { 'kubernetes.namespace': 'shop' } }] } } },
  link: kibana,
  ...p,
});

const ok = (p: Partial<LogsResponse> = {}): LogsResponse => ({
  status: 'ok',
  window,
  target: { namespace: 'shop', pods: ['checkout-1', 'checkout-2'], from: 'snapshot' },
  logs: result(),
  ...p,
});

async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

let calls = 0;

// answers serves the logs with rs in turn, the last one again and again.
function answers(...rs: LogsResponse[]) {
  calls = 0;
  fetchStub({ 'GET /api/v1/alerts/7/logs': () => json(200, rs[Math.min(calls++, rs.length - 1)]) });
}

// show renders the section and returns the links it reported.
async function show() {
  const links: (string | undefined)[] = [];
  const r = render(<LogsSection id={7} onLink={(l) => links.push(l)} />);
  await tick(0);
  return { links, container: r.container };
}

beforeEach(async () => {
  await initI18n('en');
  vi.useFakeTimers({
    now: new Date('2026-12-18T15:00:00Z'),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('LogsSection waits for the snapshot with the Kibana link', async () => {
  answers({ status: 'pending', window, logs: { ...result({ lines: [], total: 0 }), request: null } }, ok());
  const { links } = await show();
  expect(screen.getByText('Waiting for the snapshot')).toBeTruthy();
  expect(links.at(-1)).toBe(kibana);

  await tick(5000);
  expect(screen.getByText('14:38 - 14:53')).toBeTruthy();
  expect(screen.getByText('shop: checkout-1, checkout-2 (from the snapshot)')).toBeTruthy();
  expect(screen.getByText('out of memory: <b>heap</b>')).toBeTruthy(); // whitespace normalized
  expect(screen.getByRole('link', { name: 'Open in Kibana' }).getAttribute('href')).toBe(kibana);
  await tick(15_000);
  expect(calls).toBe(2);
});

test('LogsSection tells how much it shows', async () => {
  answers(ok({ logs: result({ total: 1000, total_exact: false, level_filtered: true, truncated: true }) }));
  const { container } = await show();
  expect(screen.getByText('2 of at least 1000 | errors only | answer cut to the size limit')).toBeTruthy();
  expect(container.querySelector('b')).toBe(null);
  expect(screen.getByText('Show query')).toBeTruthy();
  expect(container.querySelector('details pre')?.textContent).toContain('"kubernetes.namespace": "shop"');
});

test('LogsSection tells when the last line came before the window', async () => {
  answers(ok({ logs: result({ lines: [], total: 0, last_seen: '2026-12-18T13:20:00Z' }) }));
  await show();
  expect(screen.getByText('No lines in this window; last line at 13:20')).toBeTruthy();
});

test('LogsSection keeps the Kibana link when the logs fail', async () => {
  answers(
    ok({
      status: 'error',
      logs: { ...result({ lines: [], total: 0 }), request: null },
      logs_error: 'elasticsearch: 503 Service Unavailable',
    }),
  );
  const { links } = await show();
  expect(links.at(-1)).toBe(kibana);
  expect(screen.getByText('Could not read the logs: elasticsearch: 503 Service Unavailable')).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect(calls).toBe(2);
});

test('LogsSection shows the access logs', async () => {
  answers(
    ok({
      access: {
        lines: [{ time: '2026-12-18T14:48:00Z', status: '502', upstream_status: '502', request: 'GET /cart' }],
        total: 1,
        total_exact: true,
        upstream_statuses: { '502': 7, '200': 3 },
        request: null,
      },
    }),
  );
  await show();
  expect(screen.getByText('upstream: 502 x7, 200 x3')).toBeTruthy();
  expect(screen.getByText('GET /cart')).toBeTruthy();
});

test('LogsSection is hidden when logs are not configured', async () => {
  answers({ status: 'not_configured' });
  const { container, links } = await show();
  expect(container.innerHTML).toBe('');
  expect(links.at(-1)).toBe(undefined);
});

test('LogsSection shows no app logs without a pod to read them of', async () => {
  // No target, and the access logs failed: the answer is an error with only the link.
  answers({
    status: 'error',
    window,
    logs: { ...result({ lines: [], total: 0 }), request: null },
    access_error: 'elasticsearch: 503 Service Unavailable',
  });
  await show();
  expect(screen.getByText('Could not read the access logs: elasticsearch: 503 Service Unavailable')).toBeTruthy();
  expect(screen.queryByText('No lines in this window')).toBe(null);
});

const partial = 'Elasticsearch answered only in part, there may be more lines';

test('LogsSection says that the logs are not whole', async () => {
  answers(ok({ logs: result({ total_exact: false, partial: true }) }));
  await show();
  expect(screen.getByText(partial)).toBeTruthy();
  expect(screen.getByText('connection reset')).toBeTruthy();
});

test('LogsSection does not say that there are no lines when it cannot know', async () => {
  answers(ok({ logs: result({ lines: [], total: 0, total_exact: false, partial: true }) }));
  await show();
  expect(screen.getByText(partial)).toBeTruthy();
  expect(screen.queryByText(/No lines in this window/)).toBe(null);
});

test('LogsSection says that the access logs are not whole, also without a line', async () => {
  answers(ok({ access: { lines: [], total: 0, total_exact: false, partial: true, request: null } }));
  await show();
  expect(screen.getByText(partial)).toBeTruthy();
});
