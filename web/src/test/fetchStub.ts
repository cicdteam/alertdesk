// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { vi } from 'vitest';
import type { Me } from '../api/types';

export type Routes = Record<string, (req: Request) => Response | Promise<Response>>;

// fetchStub replaces fetch with routes keyed by "METHOD /path" (no query).
// An unknown route throws a plain Error, which the client does not take for
// a network failure, so the test fails loudly. The abort signal is ignored:
// an aborted request still gets its answer, which the caller must drop.
export function fetchStub(routes: Routes): void {
  vi.stubGlobal('fetch', async (input: string, init?: RequestInit) => {
    const url = new URL(input, location.href);
    const req = new Request(url, { method: init?.method, headers: init?.headers, body: init?.body });
    const route = routes[`${req.method} ${url.pathname}`];
    if (!route) {
      throw new Error(`fetchStub: no route for ${req.method} ${url.pathname}`);
    }
    return route(req);
  });
}

// json builds a JSON response.
export function json(status: number, body: unknown, headers?: Record<string, string>): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  });
}

// pending is an answer that never comes: the page that asked stays as it
// is, for tests that do not look at it.
export function pending(): Promise<Response> {
  return new Promise<Response>(() => undefined);
}

const me: Me = { login: 'oncall', name: 'On Call', auth_mode: 'ldap', can_silence: true };

// signedIn answers what every page asks for a user signed in through LDAP,
// with the right to silence; no source is configured.
export const signedIn = {
  'GET /api/v1/auth/me': () => json(200, me),
  'GET /api/v1/settings': () =>
    json(200, { severity_order: ['critical', 'warning', 'info'], unstored_alertnames: ['Watchdog'] }),
  'GET /api/v1/sources': () => json(200, []),
} satisfies Routes;

// cannotSilence answers me for the user of signedIn without the right to
// silence; it goes after signedIn.
export const cannotSilence = {
  'GET /api/v1/auth/me': () => json(200, { ...me, can_silence: false }),
} satisfies Routes;
