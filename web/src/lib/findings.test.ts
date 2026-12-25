// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n from 'i18next';
import { beforeEach, expect, test } from 'vitest';
import type { Alert, Container, Context, LogView, PodsView, PodView } from '../api/types';
import { initI18n } from '../i18n';
import { makeAlert } from '../test/alert';
import { own } from './feed';
import { findings, fromSnapshot, logTail, notStarted, usually, waits } from './findings';

const startsAt = '2026-12-18T14:48:00Z';

const alert = (p: Partial<Alert> = {}) => makeAlert({ id: 7, starts_at: startsAt, ...p });

const context = (count: number, median: number): Context => ({
  condition_start: startsAt,
  nearby: [],
  nearby_from: '2026-12-18T14:33:00Z',
  nearby_to: '2026-12-18T15:03:00Z',
  started_here: 1,
  other_clusters: [],
  earlier: { count, resolved: count, median_seconds: median, started_to: '2026-12-18T14:47:59.999999Z', last: [] },
  links: { runbook: '', generator: '', grafana: '' },
});

const reporters = ['kube-state-metrics'];

const snap = (a: Alert, pods?: PodsView) => ({ pods, pod: own(a.labels, reporters).pod });

// rows runs findings in Russian and keeps the key and the text of each row.
function rows(a: Alert, ctx?: Context, pods?: PodsView): [string, string][] {
  return findings(a, ctx, i18n.getFixedT('ru'), snap(a, pods)).map((r) => [r.key, r.text]);
}

// The rows that do not depend on the snapshot summary.
const resolved = { status: 'resolved' as const, ends_at: '2026-12-18T14:58:00Z' };

// The last rollout was long before the alert.
const rollout_at = '2026-12-11T10:00:00Z';

beforeEach(async () => {
  await initI18n('ru');
});

test('findings tells the crash, the limit and the deploy of a full summary', () => {
  const got = findings(
    alert({
      ...resolved,
      hint: {
        pods: 2,
        restarts: 4,
        reasons: { OOMKilled: 4 },
        exit_code: 137,
        limit: '32Mi',
        rollout_at: '2026-12-18T14:41:00Z',
        images: ['r/payments:1.42', 'r/payments:1.43'],
      },
    }),
    undefined,
    i18n.getFixedT('ru'),
  );
  expect(got).toEqual([
    { key: 'crash', label: 'Падения', text: 'OOMKilled x4, код выхода 137, по всем подам' },
    { key: 'limit', label: 'Лимит', text: '32Mi' },
    { key: 'deploy', label: 'Деплой', text: 'за 7\u00a0мин до начала (1.42 -> 1.43)' },
  ]);
});

test('findings keeps the order of the rows', () => {
  const got = rows(
    alert({
      hint: {
        pods: 1,
        restarts: 1,
        reasons: { Error: 1 },
        limit: '1Gi',
        waiting: { reason: 'ErrImagePull', image: 'r/x:0' },
        rollout_at: '2026-12-18T14:50:00Z',
        endpoints: { ready: 1, total: 3 },
        node_conditions: ['MemoryPressure', 'DiskPressure'],
      },
    }),
    context(2, 0),
  );
  expect(got).toEqual([
    ['crash', 'Error x1'],
    ['waiting', 'ErrImagePull, образ r/x:0'],
    ['limit', '1Gi'],
    ['deploy', 'через 2\u00a0мин после начала'],
    ['endpoints', 'готово 1 из 3'],
    ['node', 'MemoryPressure, DiskPressure'],
    ['earlier', '2 раза'],
    ['silenced', 'нет'],
  ]);
});

test('findings says no restarts and no deploy for pods that did not restart', () => {
  const pods: PodsView = {
    total: 2,
    pods: [pod('checkout-1', 0, { state: 'running' }), pod('checkout-2', 0, { state: 'terminated', state_reason: 'Completed' })],
  };
  expect(rows(alert({ ...resolved, hint: { pods: 2, rollout_at } }), undefined, pods)).toEqual([
    ['crash', 'нет'],
    ['deploy', 'не было за 1\u00a0ч'],
  ]);
});

// A Job has no rollouts, and those of a workload may be unread: no claim.
test('findings says nothing of a deploy when no rollout is known', () => {
  const keys = (hint: Alert['hint']) => rows(alert({ ...resolved, hint })).map(([key]) => key);
  expect(keys({ pods: 2, restarts: 1 })).toEqual(['crash']);
  expect(keys({ pods: 2, restarts: 1, rollout_at })).toEqual(['crash', 'deploy']);
});

// The container of a failed Job ended and is not restarted: the summary
// counts no restart, but it did crash.
test('findings tells the end of a container that no restart counts', () => {
  const failed = { state: 'terminated', state_reason: 'Error' };
  const pods: PodsView = {
    total: 3,
    pods: [pod('backup-1', 0, failed), pod('backup-2', 0, failed), pod('backup-3', 0, { state: 'running' })],
  };
  const of = (name: string, hint: Alert['hint'], p?: PodsView) =>
    rows(alert({ ...resolved, labels: { pod: name }, hint }), undefined, p);
  expect(of('', { pods: 3 }, pods)).toEqual([['crash', 'Error, по всем подам']]);
  expect(of('backup-1', { pods: 3 }, pods)).toEqual([['crash', 'Error']]);
  expect(of('backup-3', { pods: 3 }, pods)).toEqual([['crash', 'нет']]);
  // Until the pods load it is not known that nothing crashed.
  expect(of('', { pods: 3 })).toEqual([]);
});

test('findings claims nothing about all pods past a cut list', () => {
  expect(rows(alert({ ...resolved, hint: { pods: 500, more_pods: true, rollout_at } }))).toEqual([
    ['crash', 'проверены первые 500 подов'],
    ['deploy', 'не было за 1\u00a0ч'],
  ]);
  const crashed = alert({ ...resolved, hint: { pods: 500, more_pods: true, restarts: 4, reasons: { OOMKilled: 4 } } });
  expect(rows(crashed)[0]).toEqual(['crash', 'OOMKilled x4, проверены первые 500 подов']);
});

test('findings tells the wait of a pod instead of no crashes', () => {
  const got = findings(
    alert({ ...resolved, hint: { pods: 1, waiting: { reason: 'ImagePullBackOff', image: 'r/x:0' }, rollout_at } }),
    undefined,
    i18n.getFixedT('ru'),
  );
  expect(got).toEqual([
    { key: 'waiting', label: 'Ожидание', text: 'ImagePullBackOff, образ r/x:0' },
    { key: 'deploy', label: 'Деплой', text: 'не было за 1\u00a0ч' },
  ]);
  const created = alert({ ...resolved, hint: { pods: 1, waiting: { reason: 'ContainerCreating' } } });
  expect(rows(created)[0]).toEqual(['waiting', 'ContainerCreating']);
});

// pod is a pod of the snapshot whose container app restarted restarts times.
const pod = (name: string, restarts: number, c: Partial<Container> = {}): PodView => ({
  namespace: 'shop',
  name,
  problem: true,
  containers: [{ name: 'app', ready: false, restart_count: restarts, ...c }],
});

const checkout: PodsView = {
  total: 2,
  pods: [
    pod('checkout-1', 12, {
      last_terminated: { reason: 'OOMKilled', exit_code: 137, finished_at: '2026-12-18T14:47:00Z' },
      limits: { memory: '32Mi' },
    }),
    pod('checkout-2', 12),
  ],
};

test("findings counts the crashes of the alert's own pod", () => {
  const a = alert({ ...resolved, labels: { pod: 'checkout-1' }, hint: { pods: 2, restarts: 24, rollout_at } });
  expect(rows(a, undefined, checkout)).toEqual([
    ['crash', 'OOMKilled x12, код выхода 137'],
    ['limit', '32Mi'],
    ['deploy', 'не было за 1\u00a0ч'],
  ]);
  // A reporter's alert is about its exported pod.
  const reported = alert({
    ...resolved,
    labels: { pod: 'ksm-1', container: 'kube-state-metrics', exported_pod: 'checkout-2' },
    hint: { pods: 2, restarts: 24 },
  });
  expect(rows(reported, undefined, checkout)[0]).toEqual(['crash', '12 рестартов']);
});

test('findings takes the exit code and the limit of the latest termination in the pod', () => {
  const a = alert({ ...resolved, labels: { pod: 'checkout-1' }, hint: { pods: 1, restarts: 2 } });
  const two: PodsView = {
    total: 1,
    pods: [
      {
        namespace: 'shop',
        name: 'checkout-1',
        problem: true,
        containers: [
          {
            name: 'sidecar',
            ready: true,
            restart_count: 1,
            last_terminated: { reason: 'Error', exit_code: 1, finished_at: '2026-12-18T14:40:00Z' },
            limits: { memory: '64Mi' },
          },
          {
            name: 'app',
            ready: false,
            restart_count: 1,
            last_terminated: { reason: 'OOMKilled', exit_code: 137, finished_at: '2026-12-18T14:47:00Z' },
            limits: { memory: '32Mi' },
          },
        ],
      },
    ],
  };
  expect(rows(a, undefined, two).slice(0, 2)).toEqual([
    ['crash', '2 рестарта: Error, OOMKilled, код выхода 137'],
    ['limit', '32Mi'],
  ]);
});

test("findings takes the wait of the alert's own pod, not of another pod", () => {
  const waiting = { reason: 'ImagePullBackOff', image: 'r/x:0' };
  const pods: PodsView = {
    total: 2,
    pods: [
      pod('checkout-1', 0, { ready: true, state: 'running' }),
      pod('checkout-2', 0, { state: 'waiting', state_reason: 'ImagePullBackOff', image: 'r/x:0' }),
    ],
  };
  const healthy = alert({ ...resolved, labels: { pod: 'checkout-1' }, hint: { pods: 2, waiting } });
  expect(rows(healthy, undefined, pods)[0]).toEqual(['crash', 'нет']);
  const waits = alert({ ...resolved, labels: { pod: 'checkout-2' }, hint: { pods: 2, waiting } });
  expect(rows(waits, undefined, pods)[0]).toEqual(['waiting', 'ImagePullBackOff, образ r/x:0']);
  const missing = alert({ ...resolved, labels: { pod: 'checkout-9' }, hint: { pods: 2, waiting } });
  expect(rows(missing, undefined, pods)[0]).toEqual(['waiting', 'ImagePullBackOff, образ r/x:0, по всем подам']);
});

test('findings says the crashes of the summary cover all pods when the snapshot lacks the pod', () => {
  const a = (pods: number) => alert({ ...resolved, labels: { pod: 'checkout-9' }, hint: { pods, restarts: 24 } });
  expect(rows(a(2), undefined, checkout)[0]).toEqual(['crash', '24 рестарта, по всем подам']);
  expect(rows(a(2))[0]).toEqual(['crash', '24 рестарта, по всем подам']);
  expect(rows(a(1), undefined, checkout)[0]).toEqual(['crash', '24 рестарта']);
});

test('findings has no rows without a summary and a context', () => {
  expect(rows(alert({ ...resolved, hint: undefined }))).toEqual([]);
});

// The snapshot section tells why there is no target.
test('findings has no rows for an alert without a target', () => {
  expect(rows(alert({ ...resolved, hint: { no_target: 'not found', pods: 0 } }))).toEqual([]);
});

test('findings leaves out the earlier firings of an alert that never fired before', () => {
  expect(rows(alert(resolved), context(0, 0))).toEqual([]);
});

test('findings tells how often the alert fired before and how long it usually lasted', () => {
  expect(rows(alert(resolved), context(6, 22 * 60))).toEqual([['earlier', '6 раз, обычно 22\u00a0мин']]);
});

// What is usual takes 3 firings that ended, not 3 firings: of those that
// still fire, or whose end is not known, the median says nothing.
test('usually takes its number from the earlier firings that ended', () => {
  const e = { count: 6, median_seconds: 22 * 60, started_to: startsAt, last: [] };
  expect(usually({ ...e, resolved: 2 }, i18n.getFixedT('ru'))).toEqual([]);
  expect(usually({ ...e, resolved: 3 }, i18n.getFixedT('ru'))).toEqual(['обычно 22\u00a0мин']);
});

// The findings are dated by the snapshot only when one of them is of it.
test('fromSnapshot tells the findings of the snapshot from those of now', () => {
  const of = (a: Alert) => fromSnapshot(findings(a, context(6, 60), i18n.getFixedT('ru')));
  expect(of(alert())).toBe(false);
  expect(of(alert({ hint: { no_target: 'not found' } }))).toBe(false);
  expect(of(alert({ hint: { pods: 1, restarts: 1 } }))).toBe(true);
  expect(of(alert({ hint: { node_conditions: ['DiskPressure'] } }))).toBe(true);
});

test("waits looks at the alert's own pod before all the pods of the summary", () => {
  const waiting = { reason: 'ImagePullBackOff' };
  const pods: PodsView = {
    total: 2,
    pods: [pod('checkout-1', 0, { state: 'waiting', state_reason: 'ImagePullBackOff' }), pod('checkout-2', 4)],
  };
  // A neighbor's restarts do not make the pod one that ran.
  const h = { pods: 2, restarts: 4, waiting };
  expect(waits(h, { pods, pod: 'checkout-1' })).toBe(true);
  expect(waits(h, { pods, pod: 'checkout-2' })).toBe(false);
  expect(waits(h, {})).toBe(false);
  expect(waits({ pods: 2, waiting }, {})).toBe(true);
  expect(waits({ pods: 2 }, {})).toBe(false);
  expect(waits(undefined, {})).toBe(false);
});

test("notStarted takes the reason from the alert's own pod alone", () => {
  const waiting = { reason: 'ContainerCreating' };
  const pods: PodsView = {
    total: 3,
    pods: [
      pod('checkout-1', 0, { state: 'waiting', state_reason: 'ImagePullBackOff' }),
      pod('checkout-2', 0),
      pod('checkout-3', 4, { state: 'waiting', state_reason: 'ImagePullBackOff' }),
    ],
  };
  const h = { pods: 3, restarts: 4, waiting };
  expect(notStarted(h, { pods, pod: 'checkout-1' })).toBe('ImagePullBackOff');
  // Another pod waits: the own one runs, ran before, is gone, or is not loaded yet.
  expect(notStarted(h, { pods, pod: 'checkout-2' })).toBe(undefined);
  expect(notStarted(h, { pods, pod: 'checkout-3' })).toBe(undefined);
  expect(notStarted(h, { pods, pod: 'checkout-9' })).toBe(undefined);
  expect(notStarted(h, { pod: 'checkout-1' })).toBe(undefined);
  // The alert names no pod.
  expect(notStarted(h, { pods })).toBe('ContainerCreating');
  expect(notStarted({ pods: 3 }, { pods })).toBe(undefined);
  expect(notStarted(undefined, {})).toBe(undefined);
});

test('findings says a firing alert without a silence is not silenced', () => {
  expect(rows(alert())).toEqual([['silenced', 'нет']]);
});

// The top of the card says who silenced it until when, with its actions.
test('findings leaves out the silences of a silenced alert', () => {
  expect(rows(alert({ silenced_by: ['s1'] }))).toEqual([]);
});

test('findings leaves out whether a resolved alert is silenced', () => {
  expect(rows(alert(resolved))).toEqual([]);
});

const log = (p: Partial<LogView> = {}): LogView => ({ pod: 'payments-1', container: 'app', text: '', ...p });

test('logTail keeps the last 10 lines of the first log', () => {
  const lines = Array.from({ length: 30 }, (_, i) => `line ${i + 1}`);
  const got = logTail(
    [
      log({ previous: true, text: `${lines.join('\n')}\n` }),
      log({ text: 'current' }),
      log({ container: 'sidecar', text: 'other' }),
    ],
    {},
    i18n.getFixedT('ru'),
  );
  expect(got).toEqual({
    title: 'последние 10 строк лога payments-1/app, прошлый запуск',
    lines: lines.slice(20),
    own: false,
  });
});

// The snapshot may hold the logs of other pods of the app, or of a sidecar.
test.each([
  ['the log of the pod and container of the alert', { pod: 'payments-2', container: 'app' }, 'b-app'],
  ['the log of the pod of a reporter alert', { pod: 'ksm-1', exported_pod: 'payments-2' }, 'b-sidecar'],
  [
    'the log of the pod of a reporter alert, whose container is not the one of the pod',
    { pod: 'ksm-1', container: 'kube-state-metrics', exported_pod: 'payments-2' },
    'b-sidecar',
  ],
  ['the log of the pod when the alert names no container', { pod: 'payments-2' }, 'b-sidecar'],
  ['the first log when none is of the pod', { pod: 'payments-9' }, 'a-app'],
  ['the first log when none is of the container', { pod: 'payments-2', container: 'db' }, 'a-app'],
])('logTail takes %s', (_, labels, want) => {
  const logs = [
    log({ pod: 'payments-1', text: 'a-app' }),
    log({ pod: 'payments-2', container: 'sidecar', text: 'b-sidecar' }),
    log({ pod: 'payments-2', text: 'b-app' }),
  ];
  expect(logTail(logs, own(labels, reporters), i18n.getFixedT('ru'))?.lines).toEqual([want]);
});

test('logTail skips empty lines and counts the lines it keeps', () => {
  expect(logTail([log({ text: 'a\n\n  \nb\n' })], {}, i18n.getFixedT('ru'), 3)).toEqual({
    title: 'последние 2 строки лога payments-1/app',
    lines: ['a', 'b'],
    own: false,
  });
});

test('logTail counts one line in English', () => {
  expect(logTail([log({ text: 'only' })], {}, i18n.getFixedT('en'))?.title).toBe('last 1 log line of payments-1/app');
});

// A snapshot taken by another pod of the app has the logs of that pod.
test.each([
  [
    'a log of another pod',
    log({ pod: 'checkout-2', previous: true }),
    { pod: 'checkout-1' },
    'последние 2 строки лога checkout-2/app, прошлый запуск, соседний под',
  ],
  ['the log of its pod', log({ pod: 'checkout-1' }), { pod: 'checkout-1' }, 'последние 2 строки лога checkout-1/app'],
  [
    'the log of the pod of a reporter alert',
    log({ pod: 'checkout-1' }),
    { pod: 'ksm-1', exported_pod: 'checkout-1' },
    'последние 2 строки лога checkout-1/app',
  ],
  [
    'the log of an alert about a Deployment, with the pod of its reporter',
    log({ pod: 'checkout-1' }),
    { pod: 'ksm-1', container: 'kube-state-metrics', deployment: 'checkout' },
    'последние 2 строки лога checkout-1/app',
  ],
])('logTail titles %s by its pod and container', (_, l, labels, want) => {
  expect(logTail([{ ...l, text: 'a\nb' }], own(labels, reporters), i18n.getFixedT('ru'))?.title).toBe(want);
});

test.each([
  ['no logs', undefined],
  ['an empty list', []],
  ['an empty log', [log({ text: '\n \n' })]],
])('logTail is undefined for %s', (_, logs) => {
  expect(logTail(logs, {}, i18n.getFixedT('ru'))).toBe(undefined);
});
