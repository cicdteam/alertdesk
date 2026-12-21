// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { test as base, expect, type APIRequestContext } from '@playwright/test';

import type { Alert, Page } from '../src/api/types';

export { expect };

// The dev stack publishes on these ports (deploy/dev/compose.yaml). API is
// alertdesk-e2e and AM am-e2e, the tests' own alertdesk and Alertmanager:
// their alerts never reach the demo's.
export const API = `http://127.0.0.1:${process.env.ALERTDESK_E2E_PORT ?? '8082'}`;
export const AM = `http://127.0.0.1:${process.env.AM_E2E_PORT ?? '9095'}`;

// The dev stack's logins (deploy/dev/ldap-seed.sh), test fixtures: oncall
// may silence, viewer may not.
export const LOGIN = 'oncall';
export const PASSWORD = 'Onc4ll-Passw0rd!';
export const VIEWER_LOGIN = 'viewer';
export const VIEWER_PASSWORD = 'V1ewer-Passw0rd!';

// Signed out: no session, as a test.use({ storageState: SIGNED_OUT }) sets.
export const SIGNED_OUT = { cookies: [], origins: [] };

// This run's id, set by setup.ts: every alert of its seed carries the label
// e2e_run=<run>.
export function runID(): string {
  const run = process.env.E2E_RUN;
  if (!run) throw new Error('E2E_RUN is not set: run the tests with npm run e2e');
  return run;
}

// The apps of this run's seed: a and b with several alertnames, c with one,
// d, 60 characters without a break, with 20 long ones, and e with one alert
// that fired twice, its first firing resolved.
export function runApps(): [string, string, string, string, string] {
  const run = runID();
  return [`${run}-a`, `${run}-b`, `${run}-c`, `${run}-d`.padEnd(60, 'd'), `${run}-e`];
}

// The feed filter on this run's seed: /alerts?${runFilter()}.
export function runFilter(): string {
  return `label.e2e_run=${runID()}`;
}

// Every alert of this run's seed, the inhibited and silenced ones included.
export async function runAlerts(request: APIRequestContext): Promise<Alert[]> {
  const res = await request.get(`${API}/api/v1/alerts?${runFilter()}&inhibited=include&silenced=include`);
  expect(res.status()).toBe(200);
  return ((await res.json()) as Page).items;
}

export async function runAlert(request: APIRequestContext, alertname: string, pod?: string): Promise<Alert> {
  const a = (await runAlerts(request)).find(
    (a) => a.alertname === alertname && (pod === undefined || a.labels.pod === pod),
  );
  if (!a) throw new Error(`no ${alertname} ${pod ?? ''} of this run`);
  return a;
}

// Every test runs signed in with the session setup.ts opened, unless it sets
// storageState: SIGNED_OUT. The guard fails a test whose page logged an error
// (a CSP violation among them), threw, or got an HTTP error; a signed-out
// page may get 401, and its browser logs each as a console error.
export const test = base.extend<{ guard: undefined }>({
  // Playwright reads a fixture's dependencies from the pattern; it has none.
  // eslint-disable-next-line no-empty-pattern
  storageState: async ({}, use) => {
    const state = process.env.E2E_STATE;
    if (!state) throw new Error('E2E_STATE is not set: run the tests with npm run e2e');
    await use(JSON.parse(state) as { cookies: []; origins: [] });
  },
  guard: [
    async ({ page, storageState }, use) => {
      const signedOut = storageState === SIGNED_OUT;
      const records: string[] = [];
      page.on('console', (m) => {
        if (m.type() !== 'error') return;
        if (signedOut && m.text().includes('401')) return;
        records.push(`console: ${m.text()}`);
      });
      page.on('pageerror', (e) => records.push(`pageerror: ${e.message}`));
      page.on('response', (r) => {
        if (signedOut && r.status() === 401) return;
        if (r.status() >= 400) records.push(`HTTP ${r.status()} ${r.request().method()} ${r.url()}`);
      });
      await use(undefined);
      expect(records).toEqual([]);
    },
    { auto: true },
  ],
});
