// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, render, screen } from '@testing-library/react';
import { beforeEach, expect, test, vi } from 'vitest';
import { Freshness } from '../components/Freshness';
import { initI18n } from '../i18n';
import { fetchStub, json } from '../test/fetchStub';
import { usePoll } from './usePoll';

type Answer = { n: number; done?: boolean };

function Probe(props: { path: string | null; paused?: boolean; until?: (d: Answer) => boolean }) {
  const p = usePoll<Answer>(props.path, { paused: props.paused, until: props.until });
  return (
    <>
      <span data-testid="data">{p.data ? p.data.n : '-'}</span>
      <Freshness updatedAt={p.updatedAt} offline={p.offline} />
      <button type="button" onClick={p.reload}>
        reload
      </button>
    </>
  );
}

const offline = () => Promise.reject(new TypeError('Failed to fetch'));

// answers serves GET /api/v1/x with rs in turn, the last one again and
// again, and returns the request counter.
function answers(...rs: (() => Response | Promise<Response>)[]): () => number {
  let calls = 0;
  fetchStub({
    'GET /api/v1/x': () => {
      const r = rs[Math.min(calls, rs.length - 1)] ?? offline;
      calls++;
      return r();
    },
  });
  return () => calls;
}

const ok = (n: number, done?: boolean) => () => json(200, { n, done });

const data = () => screen.getByTestId('data').textContent;
const banner = () => screen.queryByRole('status')?.textContent;

// tick moves the fake clock and lets the answered fetches settle.
async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

beforeEach(async () => {
  await initI18n('en');
  vi.useFakeTimers({
    now: new Date(2026, 11, 18, 13, 50), // local time
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('the offline banner dates data from before today', () => {
  render(<Freshness updatedAt={new Date(2026, 11, 17, 13, 50)} offline />);
  expect(banner()).toMatch(/^No connection, data as of \D*17\D*13:50$/);
});

test('usePoll polls again after 15 s', async () => {
  const calls = answers(ok(1), ok(2));
  render(<Probe path="/api/v1/x" />);
  await tick(0);
  expect([calls(), data()]).toEqual([1, '1']);
  await tick(14_999);
  expect(calls()).toBe(1);
  await tick(1);
  expect([calls(), data()]).toEqual([2, '2']);
});

test('usePoll keeps data when offline', async () => {
  const calls = answers(ok(1), offline, ok(3));
  render(<Probe path="/api/v1/x" />);
  await tick(0);
  expect(screen.getByText('updated 0 sec. ago')).toBeTruthy();
  expect(banner()).toBe(undefined);

  await tick(15_000);
  expect([calls(), data()]).toEqual([2, '1']);
  expect(banner()).toBe('No connection, data as of 13:50');
  expect(screen.getByText('updated 15 sec. ago')).toBeTruthy();

  await tick(15_000);
  expect([calls(), data()]).toEqual([3, '3']);
  expect(banner()).toBe(undefined);
});

test('usePoll makes no request while paused', async () => {
  const calls = answers(ok(1));
  const { rerender } = render(<Probe path="/api/v1/x" />);
  await tick(0);
  rerender(<Probe path="/api/v1/x" paused />);
  await tick(60_000);
  expect([calls(), data()]).toEqual([1, '1']);
});

test('usePoll stops at a terminal answer until reloaded', async () => {
  const calls = answers(ok(1), ok(2, true), ok(3, true));
  render(<Probe path="/api/v1/x" until={(d) => d.done === true} />);
  await tick(0);
  await tick(15_000);
  expect([calls(), data()]).toEqual([2, '2']);
  await tick(60_000);
  expect(calls()).toBe(2);

  await act(() => screen.getByRole('button', { name: 'reload' }).click());
  await tick(0);
  expect([calls(), data()]).toEqual([3, '3']);
});

test('usePoll skips ticks while the page is hidden', async () => {
  let hidden = false;
  vi.spyOn(document, 'hidden', 'get').mockImplementation(() => hidden);
  const calls = answers(ok(1), ok(2));
  render(<Probe path="/api/v1/x" />);
  await tick(0);
  hidden = true;
  await tick(60_000);
  expect(calls()).toBe(1);

  hidden = false;
  act(() => document.dispatchEvent(new Event('visibilitychange')));
  await tick(0);
  expect([calls(), data()]).toEqual([2, '2']);
});

// A card opened in a background tab names it by its alert, before it is seen.
test('usePoll loads a page that is hidden from the start, once', async () => {
  let hidden = true;
  vi.spyOn(document, 'hidden', 'get').mockImplementation(() => hidden);
  const calls = answers(ok(1), ok(2));
  render(<Probe path="/api/v1/x" />);
  await tick(0);
  expect([calls(), data()]).toEqual([1, '1']);
  await tick(60_000);
  expect(calls()).toBe(1);

  hidden = false;
  act(() => document.dispatchEvent(new Event('visibilitychange')));
  await tick(0);
  expect([calls(), data()]).toEqual([2, '2']);
});

test('usePoll waits for a path and refetches when it changes', async () => {
  let paths: string[] = [];
  fetchStub({
    'GET /api/v1/x': (req) => {
      paths = [...paths, new URL(req.url).search];
      return json(200, { n: paths.length });
    },
  });
  const { rerender } = render(<Probe path={null} />);
  await tick(60_000);
  expect([paths, data()]).toEqual([[], '-']);

  rerender(<Probe path="/api/v1/x?a=1" />);
  await tick(0);
  rerender(<Probe path="/api/v1/x?a=2" />);
  expect(data()).toBe('-'); // the answer of another path is not shown
  await tick(0);
  expect([paths, data()]).toEqual([['?a=1', '?a=2'], '2']);
});

test('usePoll stops after a client error until reloaded', async () => {
  const calls = answers(() => json(404, { error: 'not found' }), ok(2));
  render(<Probe path="/api/v1/x" />);
  await tick(0);
  await tick(60_000);
  expect([calls(), data()]).toEqual([1, '-']);

  await act(() => screen.getByRole('button', { name: 'reload' }).click());
  await tick(0);
  expect([calls(), data()]).toEqual([2, '2']);
});

test('usePoll keeps polling after a 4xx that alertdesk did not send', async () => {
  const calls = answers(
    () => new Response('<h1>404 Not Found</h1>', { status: 404 }),
    () => json(403, { message: 'no route' }),
    ok(3),
  );
  render(<Probe path="/api/v1/x" />);
  await tick(0);
  await tick(30_000);
  expect([calls(), data()]).toEqual([3, '3']);
});

test('usePoll keeps polling after a 401, 408, 429 or 500', async () => {
  const calls = answers(
    () => json(401, { error: 'unauthorized' }),
    () => json(408, { error: 'timeout' }),
    () => json(429, { error: 'too many requests' }),
    () => json(500, { error: 'internal error' }),
    ok(5),
  );
  render(<Probe path="/api/v1/x" />);
  await tick(0);
  await tick(60_000);
  expect([calls(), data()]).toEqual([5, '5']);
});
