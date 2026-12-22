// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { expect, test } from 'vitest';
import type { Alert } from '../api/types';
import { makeAlert } from '../test/alert';
import { endKnown, groupAlerts, keepUnchanged, own, subject, titled } from './feed';

const now = new Date('2026-12-18T15:00:00Z');
const order = ['critical', 'warning', 'info'];

// ago is the time m minutes before now.
const ago = (m: number) => new Date(now.getTime() - m * 60e3).toISOString();

// resolved is a row that started m minutes ago and lasted d minutes.
const resolved = (id: number, m: number, d: number, p: Partial<Alert> = {}) =>
  makeAlert({ id, status: 'resolved', starts_at: ago(m), ends_at: ago(m - d), resolved_by: 'am', ...p });

const ids = (rows: Alert[]) => rows.map((r) => r.id);

test('groupAlerts in app mode groups every alert of an app in a cluster, firing groups first', () => {
  const rows = [
    makeAlert({ id: 1, alertname: 'HighErrorRate', app: 'payments', starts_at: ago(5) }),
    resolved(2, 300, 10, { app: 'payments' }),
    makeAlert({ id: 3, app: 'payments', starts_at: ago(60) }),
    resolved(4, 120, 20, { app: 'shop' }),
    makeAlert({ id: 5, app: 'payments', cluster: 'prod-2', starts_at: ago(30) }),
  ];
  const groups = groupAlerts(rows, 'app', order);
  expect(groups.map((g) => [g.title, ids(g.rows), g.firing, g.resolved, g.latest])).toEqual([
    ['payments', [1, 3, 2], 2, 1, ago(5)],
    ['payments', [5], 1, 0, ago(30)],
    ['shop', [4], 0, 1, ago(120)],
  ]);
  expect(groups[0]?.alertnames).toEqual([
    { name: 'KubePodCrashLooping', count: 2 },
    { name: 'HighErrorRate', count: 1 },
  ]);
});

test('groupAlerts puts the firing rows of a group first, then the newest', () => {
  const rows = [
    makeAlert({ id: 1, alertname: 'HighErrorRate', starts_at: ago(600) }),
    ...[2, 3, 4, 5, 6, 7].map((id) => resolved(id, id * 10, 5)),
    makeAlert({ id: 8, starts_at: ago(300) }),
  ];
  const [g] = groupAlerts(rows, 'app', order);
  expect(ids(g?.rows ?? [])).toEqual([8, 1, 2, 3, 4, 5, 6, 7]);
  expect(g?.latest).toBe(ago(20));
});

test('groupAlerts lists the alertnames of a group by count, then by name', () => {
  const rows = [
    makeAlert({ id: 1, alertname: 'TargetDown' }),
    makeAlert({ id: 2, alertname: 'HighErrorRate' }),
    makeAlert({ id: 3, alertname: 'KubePodCrashLooping' }),
    makeAlert({ id: 4, alertname: 'TargetDown' }),
  ];
  expect(groupAlerts(rows, 'app', order)[0]?.alertnames).toEqual([
    { name: 'TargetDown', count: 2 },
    { name: 'HighErrorRate', count: 1 },
    { name: 'KubePodCrashLooping', count: 1 },
  ]);
});

test('groupAlerts keys app mode by node when there is no app', () => {
  const rows = [
    makeAlert({ id: 1, app: '', node: 'worker-1' }),
    makeAlert({ id: 2, app: '', node: 'worker-2', alertname: 'NodeNetworkDown' }),
    makeAlert({ id: 3, app: '', node: 'worker-1', alertname: 'NodeNetworkDown' }),
  ];
  expect(groupAlerts(rows, 'app', order).map((g) => [g.title, ids(g.rows)])).toEqual([
    ['worker-1', [3, 1]],
    ['worker-2', [2]],
  ]);
});

test('groupAlerts keys an app by its namespace too, a node by itself', () => {
  const ns = (namespace: string) => ({ labels: { namespace } });
  const rows = [
    makeAlert({ id: 1, app: 'payments', ...ns('shop'), starts_at: ago(1) }),
    makeAlert({ id: 2, app: 'payments', ...ns('shop2'), starts_at: ago(2) }),
    makeAlert({ id: 3, app: 'payments', ...ns('shop'), starts_at: ago(3) }),
    makeAlert({ id: 4, app: 'payments', starts_at: ago(4) }),
    makeAlert({ id: 5, app: '', node: 'worker-1', ...ns('kube-system'), starts_at: ago(5) }),
    makeAlert({ id: 6, app: '', node: 'worker-1', ...ns('monitoring'), starts_at: ago(6) }),
  ];
  expect(groupAlerts(rows, 'app', order).map((g) => [g.title, ids(g.rows)])).toEqual([
    ['shop/payments', [1, 3]],
    ['shop2/payments', [2]],
    ['payments', [4]],
    ['worker-1', [5, 6]],
  ]);
});

test('groupAlerts in alert mode merges an alert across clusters and apps', () => {
  const rows = [
    makeAlert({ id: 1, cluster: 'prod-1', starts_at: ago(10) }),
    makeAlert({ id: 2, cluster: 'prod-2', app: 'shop', starts_at: ago(5) }),
  ];
  expect(groupAlerts(rows, 'app', order)).toHaveLength(2);
  expect(groupAlerts(rows, 'alert', order).map((g) => [g.title, ids(g.rows), g.alertnames])).toEqual([
    ['KubePodCrashLooping', [2, 1], [{ name: 'KubePodCrashLooping', count: 2 }]],
  ]);
  expect(groupAlerts(rows, 'none', order).map((g) => [g.title, ids(g.rows)])).toEqual([
    ['KubePodCrashLooping', [2]],
    ['KubePodCrashLooping', [1]],
  ]);
});

test('groupAlerts ranks firing groups by severity, then by the newest start', () => {
  const rows = [
    makeAlert({ id: 1, alertname: 'A', severity: 'info', starts_at: ago(1) }),
    makeAlert({ id: 2, alertname: 'B', severity: 'page', starts_at: ago(2) }),
    makeAlert({ id: 3, alertname: 'C', severity: 'critical', starts_at: ago(3) }),
    resolved(4, 0, 0, { alertname: 'D', severity: 'critical' }),
    makeAlert({ id: 5, alertname: 'E', severity: 'info', starts_at: ago(4) }),
  ];
  expect(groupAlerts(rows, 'alert', order).map((g) => [g.title, g.worst])).toEqual([
    ['C', 'critical'],
    ['B', '?'],
    ['A', 'info'],
    ['E', 'info'],
    ['D', 'critical'],
  ]);
});

// "?" ranks as warning: of the two the known one is the worst.
test('groupAlerts takes a known severity for the worst of equal rank', () => {
  const rows = [
    makeAlert({ id: 1, severity: '', starts_at: ago(1) }),
    makeAlert({ id: 2, severity: 'warning', starts_at: ago(2) }),
  ];
  expect(groupAlerts(rows, 'app', order).map((g) => g.worst)).toEqual(['warning']);
});

test('groupAlerts marks a group flapping by its alert that started most often in 24 h', () => {
  const rows = [
    ...[1, 2, 3].map((id) => resolved(id, id * 60, id, { fingerprint: 'same', starts_24h: 3 })),
    makeAlert({ id: 10, fingerprint: 'other', starts_at: ago(200) }),
  ];
  expect(groupAlerts(rows, 'app', order)[0]?.flap).toEqual({ count: 3, usualMs: 120_000 });
});

// Under status=firing the feed holds only the last start of an alert.
test('groupAlerts marks a flapping alert whose earlier starts the feed does not hold', () => {
  const rows = [makeAlert({ id: 1, starts_24h: 4 }), makeAlert({ id: 2, fingerprint: 'other' })];
  expect(groupAlerts(rows, 'app', order)[0]?.flap).toEqual({ count: 4, usualMs: 0 });
});

test('groupAlerts tells no usual duration of a flapping alert from fewer than 3 that ended', () => {
  const same = { fingerprint: 'same', starts_24h: 4 };
  const rows = [
    makeAlert({ id: 1, ...same }),
    resolved(2, 120, 2, same),
    resolved(3, 180, 3, same),
    // When this one ended is unknown.
    resolved(4, 240, 60, { ...same, resolved_by: 'source_removed' }),
    // Another alert, and the same fingerprint of another Alertmanager.
    resolved(5, 300, 5, { fingerprint: 'other' }),
    resolved(6, 300, 5, { fingerprint: 'same', source: 'am-2' }),
  ];
  expect(groupAlerts(rows, 'app', order)[0]?.flap).toEqual({ count: 4, usualMs: 0 });
});

// An Alertmanager that was silent for hours has its alerts closed that late:
// all that is known is when they were last seen.
test('endKnown tells when an alert ended from when it was last seen', () => {
  // Ended 30 min ago by ends_at, closed so many minutes later.
  const known = (resolved_by: Alert['resolved_by'], later: number) =>
    endKnown(resolved(1, 60, 30, { resolved_by, updated_at: ago(30 - later) }));
  for (const by of ['poll', 'rules', 'superseded'] as const) {
    expect([by, known(by, 6), known(by, 20)]).toEqual([by, true, false]);
  }
  // Alertmanager says itself when it ended, however late that arrives.
  expect(known('am', 20)).toBe(true);
  expect(known('source_removed', 0)).toBe(false);
});

// 31 deployments that broke once each are no flapping.
test('groupAlerts does not count different alerts as flapping', () => {
  const rows = Array.from({ length: 31 }, (_, i) => makeAlert({ id: i, starts_at: ago(i) }));
  expect(groupAlerts(rows, 'alert', order)[0]?.flap).toBe(undefined);
});

test('keepUnchanged keeps the objects that did not change, in the order of next', () => {
  const prev = [
    makeAlert({ id: 1, hint: { pods: 1, restarts: 2 } }),
    makeAlert({ id: 2 }),
    makeAlert({ id: 3, hint: { pods: 1 } }),
    makeAlert({ id: 4, snapshot_status: 'pending' }),
  ];
  const next = [
    makeAlert({ id: 5 }),
    makeAlert({ id: 3, hint: { pods: 1, restarts: 1 } }),
    makeAlert({ id: 2, updated_at: '2026-12-18T15:00:00Z' }),
    makeAlert({ id: 1, hint: { pods: 1, restarts: 2 } }),
    // The snapshot worker sets the status without touching updated_at.
    makeAlert({ id: 4, snapshot_status: 'failed' }),
  ];
  const got = keepUnchanged(prev, next);
  expect(ids(got)).toEqual([5, 3, 2, 1, 4]);
  expect(got[0]).toBe(next[0]);
  expect(got[1]).toBe(next[1]);
  expect(got[2]).toBe(next[2]);
  expect(got[3]).toBe(prev[0]);
  expect(got[4]).toBe(next[4]);
});

// Starts leave the 24 h one by one: only what the feed shows of them counts.
test('keepUnchanged replaces an alert when its flapping changed, not at every start that grew old', () => {
  const next = [makeAlert({ id: 1, starts_24h: 3 }), makeAlert({ id: 2, starts_24h: 0 })];
  const prev = [makeAlert({ id: 1, starts_24h: 2 }), makeAlert({ id: 2, starts_24h: 1 })];
  const got = keepUnchanged(prev, next);
  expect(got[0]).toBe(next[0]);
  expect(got[1]).toBe(prev[1]);
});

const ksm = { container: 'kube-state-metrics', pod: 'kube-state-metrics-7b54-tjdmh', namespace: 'monitoring' };
const reporters = ['kube-state-metrics', 'ingress/controller'];

// The cases of internal/snapshot/plan.go: the card and the snapshot must be
// about the same thing.
test('subject is what an alert is about, not the reporter of its metric', () => {
  const cases: [Record<string, string>, string, [string, string] | undefined][] = [
    [{ pod: 'api-1' }, 'worker-1', ['pod', 'api-1']],
    [{ ...ksm, exported_pod: 'api-1' }, '', ['pod', 'api-1']],
    [{ ...ksm, deployment: 'api' }, '', ['deployment', 'api']],
    [{ ...ksm, job_name: 'backup' }, 'worker-1', ['job_name', 'backup']],
    // The exporter's own Deployment, whose name starts the name of its pod.
    [{ ...ksm, deployment: 'kube-state-metrics' }, '', ['deployment', 'kube-state-metrics']],
    [{ ...ksm, deployment: 'agent', exported_deployment: 'api' }, '', ['deployment', 'api']],
    // Of the reporter alone nothing is known but the node.
    [{ ...ksm }, 'worker-1', ['node', 'worker-1']],
    [{ ...ksm }, '', undefined],
    // A reporter named with its namespace is one only there.
    [{ container: 'controller', namespace: 'ingress', pod: 'ingress-1' }, '', undefined],
    [{ container: 'controller', namespace: 'shop', pod: 'api-1' }, '', ['pod', 'api-1']],
    // An exported namespace is of the subject, so the pod is the scraper's.
    [{ pod: 'agent-1', namespace: 'monitoring', exported_namespace: 'shop' }, '', undefined],
    [{ deployment: 'api', pod: 'api-7b54-tjdmh' }, '', ['pod', 'api-7b54-tjdmh']],
    [{}, 'worker-1', ['node', 'worker-1']],
    [{ node: 'worker-1', pod: ksm.pod }, 'worker-1', ['node', 'worker-1']],
    [{ node: 'worker-1', pod: 'api-1' }, 'worker-1', ['pod', 'api-1']],
    [{}, '', undefined],
  ];
  for (const [labels, node, want] of cases) {
    expect(subject({ labels, node }, reporters), JSON.stringify(labels)).toEqual(want);
  }
});

test('own is the pod and the container of the alert, not of the reporter', () => {
  expect(own({ pod: 'api-1', container: 'app' }, reporters)).toEqual({ pod: 'api-1', container: 'app' });
  expect(own({ ...ksm, exported_pod: 'api-1' }, reporters)).toEqual({ pod: 'api-1', container: undefined });
  expect(own({ ...ksm, exported_pod: 'api-1', exported_container: 'app' }, reporters)).toEqual({
    pod: 'api-1',
    container: 'app',
  });
  expect(own(ksm, reporters)).toEqual({ pod: undefined, container: undefined });
});

test('titled puts the app before a title that does not name it', () => {
  expect(titled('Pod is crash looping', 'shop/api', 'api')).toBe('shop/api: Pod is crash looping');
  expect(titled('TargetDown', '')).toBe('TargetDown');
});

// "api" is in "rapid" and in the name of another app.
test('titled looks for the app as a whole name', () => {
  for (const title of ['Error rate rises rapidly at api2', 'api-gateway is slow', 'web-api is slow']) {
    expect(titled(title, 'shop/api', 'api')).toBe(`shop/api: ${title}`);
  }
  for (const title of ['api is slow', 'Pod "shop/api" is slow', 'Too many errors of api.']) {
    expect(titled(title, 'shop/api', 'api')).toBe(title);
  }
  // The dot of a name is a dot.
  expect(titled('Node 10x0.0.1 is down', '10.0.0.1')).toBe('10.0.0.1: Node 10x0.0.1 is down');
});
