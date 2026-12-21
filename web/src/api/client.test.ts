// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { expect, test, vi } from 'vitest';
import { fetchStub, json } from '../test/fetchStub';
import { ApiError, getJSON, onUnauthorized, sendJSON } from './client';

async function caught(p: Promise<unknown>): Promise<ApiError> {
  const e = await p.then(
    () => undefined,
    (err: unknown) => err,
  );
  if (!(e instanceof ApiError)) {
    throw new Error(`want an ApiError, got ${String(e)}`);
  }
  return e;
}

test('getJSON returns the body', async () => {
  fetchStub({ 'GET /api/v1/alerts': () => json(200, { items: [] }) });
  expect(await getJSON('/api/v1/alerts?cluster=prod-1')).toEqual({ items: [] });
});

test('an error answer becomes an ApiError with its code', async () => {
  fetchStub({ 'GET /api/v1/alerts': () => json(400, { error: 'bad' }) });
  const e = await caught(getJSON('/api/v1/alerts'));
  expect([e.status, e.code, e.body]).toEqual([400, 'bad', { error: 'bad' }]);
  expect(e.retryAfter).toBe(undefined);
});

test('Retry-After is read in seconds', async () => {
  fetchStub({
    'POST /api/v1/auth/login': () => json(429, { error: 'too_many_attempts' }, { 'Retry-After': '120' }),
  });
  const e = await caught(sendJSON('POST', '/api/v1/auth/login', { login: 'oncall', password: 'x' }));
  expect([e.status, e.code, e.retryAfter]).toEqual([429, 'too_many_attempts', 120]);
});

test('a failed fetch is a network error', async () => {
  vi.stubGlobal('fetch', () => Promise.reject(new TypeError('Failed to fetch')));
  const e = await caught(getJSON('/api/v1/alerts'));
  expect([e.status, e.code]).toEqual([0, 'network']);
});

test('a timeout is a network error', async () => {
  vi.stubGlobal('fetch', () => Promise.reject(new DOMException('signal timed out', 'TimeoutError')));
  const e = await caught(getJSON('/api/v1/alerts'));
  expect([e.status, e.code]).toEqual([0, 'network']);
});

test('sendJSON sends the method and the JSON body', async () => {
  let got: unknown;
  fetchStub({
    'POST /api/v1/silences': async (req) => {
      got = [req.headers.get('Content-Type'), await req.json()];
      return json(201, { id: 'abc' });
    },
  });
  expect(await sendJSON('POST', '/api/v1/silences', { comment: 'x' })).toEqual({ id: 'abc' });
  expect(got).toEqual(['application/json', { comment: 'x' }]);
});

test('sendJSON resolves undefined on 204', async () => {
  fetchStub({ 'DELETE /api/v1/silences/prod-1/abc': () => new Response(null, { status: 204 }) });
  expect(await sendJSON('DELETE', '/api/v1/silences/prod-1/abc')).toBe(undefined);
});

test('a 401 calls onUnauthorized, except from login', async () => {
  fetchStub({
    'GET /api/v1/alerts': () => json(401, { error: 'unauthenticated' }),
    'POST /api/v1/auth/login': () => json(401, { error: 'invalid_credentials' }),
  });
  const fn = vi.fn();
  const off = onUnauthorized(fn);
  try {
    expect((await caught(sendJSON('POST', '/api/v1/auth/login', {}))).code).toBe('invalid_credentials');
    expect(fn).toHaveBeenCalledTimes(0);
    expect((await caught(getJSON('/api/v1/alerts'))).status).toBe(401);
    expect(fn).toHaveBeenCalledTimes(1);
  } finally {
    off();
  }
});

test('an abort while the body is read is a network error', async () => {
  // The body arrives only after the abort, as when the 20 s timeout runs out
  // in the middle of a large answer.
  vi.stubGlobal('fetch', (_: string, init?: RequestInit) => {
    const body = new ReadableStream({
      start(c) {
        init?.signal?.addEventListener('abort', () => c.error(init.signal?.reason));
      },
    });
    return Promise.resolve(new Response(body, { status: 200 }));
  });
  const ctl = new AbortController();
  const p = caught(getJSON('/api/v1/alerts', ctl.signal));
  ctl.abort();
  const e = await p;
  expect([e.status, e.code]).toEqual([0, 'network']);
});

test('a malformed OK body keeps its status', async () => {
  fetchStub({ 'GET /api/v1/alerts': () => new Response('{', { status: 200 }) });
  const e = await caught(getJSON('/api/v1/alerts'));
  expect([e.status, e.code]).toEqual([200, '']);
});
