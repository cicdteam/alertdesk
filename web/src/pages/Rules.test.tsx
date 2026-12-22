// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import type { RuleSource, RuleView, RulesResponse } from '../api/types';
import { App } from '../App';
import { initI18n } from '../i18n';
import { fetchStub, json, pending, signedIn } from '../test/fetchStub';

// rule is a healthy inactive rule of prod-1 with a severity and a runbook.
const rule = (p: Partial<RuleView> & Pick<RuleView, 'name' | 'expr'>): RuleView => ({
  cluster: 'prod-1',
  origin: 0,
  group: 'kubernetes-apps',
  for: 0,
  for_seconds: 0,
  labels: { severity: 'warning' },
  annotations: { runbook_url: 'https://runbooks.example.com/r' },
  state: 'inactive',
  health: 'ok',
  active_count: 0,
  no_severity: false,
  no_runbook: false,
  ...p,
});

const rules: RuleView[] = [
  rule({
    name: 'KubePodCrashLooping',
    expr: 'increase(kube_pod_container_status_restarts_total[10m]) > 3',
    state: 'firing',
    active_count: 2,
    for: 900e9,
    for_seconds: 900,
  }),
  rule({ name: 'PodNotReady', expr: 'kube_pod_container_status_waiting_reason{reason="CrashLoopBackOff"} == 1' }),
  rule({
    name: 'HighErrorRate',
    group: 'shop',
    expr: 'sum(rate(http_requests_total{code=~"5.."}[5m])) > 1 or vector(0) # <script>alert(1)</script>',
    health: 'err',
    last_error: 'bad_data: <b>parse error</b>',
  }),
  rule({ name: 'AppDown', expr: 'up{job="api"} == 0', annotations: null, no_runbook: true }),
];

const sources: RuleSource[] = [
  { cluster: 'prod-1', origin: 0, last_ok_at: '2026-12-18T14:59:00Z' },
  // Recovered: the error stays in the row, the source reads fine again.
  {
    cluster: 'prod-1',
    origin: 1,
    last_ok_at: '2026-12-18T14:59:00Z',
    last_error_at: '2026-12-18T12:00:00Z',
    last_error: 'old failure',
  },
  {
    cluster: 'prod-2',
    origin: 1,
    last_ok_at: '2026-12-18T14:10:00Z',
    last_error_at: '2026-12-18T14:59:00Z',
    last_error: 'dial tcp: i/o <timeout>',
  },
];

async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

let asked: string[];

// open renders path signed in; GET /api/v1/rules answers with answer.
async function open(
  path: string,
  answer: (req: Request) => Response | Promise<Response> = () => json(200, { rules, sources } satisfies RulesResponse),
) {
  asked = [];
  fetchStub({
    ...signedIn,
    'GET /api/v1/rules': (req) => {
      asked.push(new URL(req.url).search);
      return answer(req);
    },
  });
  render(
    <MemoryRouter initialEntries={[path]}>
      <App />
    </MemoryRouter>,
  );
  await tick(0);
}

// problemsOnly is the label of ?problems=1.
const problemsOnly = 'only with errors or without severity/runbook';

// failingOnly is the label of ?broken=1.
const failingOnly = 'only failing to evaluate';

// names are the rule names shown, in order.
const names = () => Array.from(document.querySelectorAll('.rule-list > li b'), (b) => b.textContent);

beforeEach(async () => {
  await initI18n('en');
  vi.useFakeTimers({
    now: new Date('2026-12-18T15:00:00Z'),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('Rules puts the failing rule first, then by name', async () => {
  await open('/rules');
  expect(names()).toEqual(['HighErrorRate', 'AppDown', 'KubePodCrashLooping', 'PodNotReady']);
  // A rule with active alerts links to them in the feed.
  expect(
    screen.getByText('KubePodCrashLooping', { selector: 'b' }).closest('a')?.getAttribute('href'),
  ).toBe('/alerts?cluster=prod-1&alertname=KubePodCrashLooping&status=firing');
  expect(screen.getByText('AppDown', { selector: 'b' }).closest('a')).toBe(null);
  expect(screen.getByText('2 active')).toBeTruthy();
  expect(screen.getByText('for 15m')).toBeTruthy();
  expect(screen.getByText('no runbook')).toBeTruthy();

  await tick(59_000);
  expect(asked).toEqual(['']);
  await tick(1_000);
  expect(asked).toEqual(['', '']);
});

test('Rules does not link a rule whose alerts are never stored', async () => {
  const more = [
    rule({ name: 'Watchdog', expr: 'vector(1)', state: 'firing', active_count: 1 }),
    rule({ name: 'NodeDown', expr: 'up == 0', state: 'firing', active_count: 1 }),
  ];
  await open('/rules', () => json(200, { rules: more, sources }));
  // The feed would be empty: ingest drops Watchdog, so the name and the
  // count stay text.
  expect(screen.getByText('Watchdog', { selector: 'b' }).closest('a')).toBe(null);
  expect(screen.getAllByText('1 active')).toHaveLength(2);
  expect(document.querySelectorAll('main a[href*="Watchdog"]')).toHaveLength(0);
  expect(screen.getByText('NodeDown', { selector: 'b' }).closest('a')?.getAttribute('href')).toBe(
    '/alerts?cluster=prod-1&alertname=NodeDown&status=firing',
  );
});

test('Rules shows the expression and the error as text', async () => {
  await open('/rules');
  expect(screen.getByText(rules[2]?.expr ?? '', { selector: 'code' })).toBeTruthy();
  expect(screen.getByText('bad_data: <b>parse error</b>')).toBeTruthy();
  expect(document.querySelector('main script')).toBe(null);
  expect(document.querySelectorAll('main b')).toHaveLength(rules.length); // the names only
});

test('Rules filters by a substring of the name or the expression', async () => {
  await open('/rules?q=crash');
  expect(names()).toEqual(['KubePodCrashLooping', 'PodNotReady']);
  expect(asked).toEqual(['']); // filtered here, not by the API
});

test('Rules shows only the problems on request', async () => {
  await open('/rules');
  fireEvent.click(screen.getByLabelText(problemsOnly));
  await tick(0);
  expect(names()).toEqual(['HighErrorRate', 'AppDown']);
});

test('Rules shows only the failing rules for ?broken=1', async () => {
  const more = [
    ...rules,
    rule({ name: 'Alpha', expr: 'a', last_error: 'x' }),
    rule({ name: 'Beta', expr: 'b', health: 'unknown' }),
  ];
  await open('/rules?broken=1', () => json(200, { rules: more, sources }));
  // Not the rule without a runbook, nor the one of unknown health.
  expect(names()).toEqual(['Alpha', 'HighErrorRate']);
});

test('Rules shows the ?broken=1 filter checked and drops it on uncheck', async () => {
  await open('/rules?broken=1');
  const box = screen.getByLabelText(failingOnly) as HTMLInputElement;
  expect(box.checked).toBe(true);
  expect(names()).toEqual(['HighErrorRate']);
  fireEvent.click(box);
  await tick(0);
  expect(box.checked).toBe(false);
  expect(names()).toEqual(['HighErrorRate', 'AppDown', 'KubePodCrashLooping', 'PodNotReady']);
});

test('Rules names the ?broken=1 filter in Russian', async () => {
  await initI18n('ru');
  await open('/rules?broken=1');
  expect((screen.getByLabelText('только с ошибками вычисления') as HTMLInputElement).checked).toBe(true);
});

test('Rules says what "problems only" keeps, in Russian', async () => {
  await initI18n('ru');
  await open('/rules');
  fireEvent.click(screen.getByLabelText('только с ошибками или без severity/runbook'));
  await tick(0);
  expect(names()).toEqual(['HighErrorRate', 'AppDown']);
});

test('Rules tells which rules source fails, on top', async () => {
  await open('/rules');
  const banner = screen.getByText('prod-2 rules source 1: dial tcp: i/o <timeout> since 14:10');
  const list = document.querySelector('.rule-list') as Element;
  expect(banner.compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(screen.queryByText('old failure', { exact: false })).toBe(null);
});

test('Rules asks the API for one cluster', async () => {
  await open('/rules');
  fireEvent.change(screen.getByLabelText('Cluster'), { target: { value: 'prod-2' } });
  await tick(0);
  expect(asked).toEqual(['', '?cluster=prod-2']);
});

test('Rules keeps its filters while another cluster loads', async () => {
  await open('/rules', (req) => (new URL(req.url).search ? pending() : json(200, { rules, sources })));
  const select = screen.getByLabelText('Cluster');
  select.focus();
  fireEvent.change(select, { target: { value: 'prod-2' } });
  await tick(0);
  expect(asked).toEqual(['', '?cluster=prod-2']);
  expect(document.activeElement).toBe(select);
  expect(screen.getByRole('heading', { name: 'Rules' })).toBeTruthy();
  expect(names()).toEqual([]);
});

test('Rules filters by state', async () => {
  await open('/rules?state=firing');
  expect(names()).toEqual(['KubePodCrashLooping']);
});

test('Rules shows the problems only for ?problems=1', async () => {
  await open('/rules?problems=0');
  expect(names()).toEqual(['HighErrorRate', 'AppDown', 'KubePodCrashLooping', 'PodNotReady']);
  expect((screen.getByLabelText(problemsOnly) as HTMLInputElement).checked).toBe(false);
});

test('Rules puts only the failing rules first and mutes an unknown health', async () => {
  const mixed = [
    rule({ name: 'Zeta', expr: 'z', health: 'err' }),
    rule({ name: 'Beta', expr: 'b', health: 'unknown' }),
    rule({ name: 'Alpha', expr: 'a', last_error: 'x' }),
    rule({ name: 'Gamma', expr: 'g' }),
  ];
  await open('/rules', () => json(200, { rules: mixed, sources: [] }));
  expect(names()).toEqual(['Alpha', 'Zeta', 'Beta', 'Gamma']);
  // One that answers with an error is no better than one that fails. Both are
  // outlined: red fill is for a critical alert alone.
  expect(screen.getAllByText('fails to evaluate').map((b) => b.className)).toEqual(Array(2).fill('badge status-firing'));
  expect(screen.getByText('not evaluated yet').className).toBe('badge status-muted');
  expect(screen.getByText('evaluates').className).toBe('badge state-ok');
  // An unknown health is a problem all the same.
  fireEvent.click(screen.getByLabelText(problemsOnly));
  await tick(0);
  expect(names()).toEqual(['Alpha', 'Zeta', 'Beta']);
});

test('Rules offers a retry when the first load fails', async () => {
  let fail = true;
  await open('/rules', () => (fail ? json(500, { error: 'internal error' }) : json(200, { rules, sources })));
  expect(screen.getByRole('alert').textContent).toBe('Could not load the data.');
  fail = false;
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect(names()).toEqual(['HighErrorRate', 'AppDown', 'KubePodCrashLooping', 'PodNotReady']);
});

test('Rules names the tab after the page', async () => {
  await open('/rules');
  expect(document.title).toBe(`${screen.getByRole('heading', { level: 1 }).textContent} - alertdesk`);
});
