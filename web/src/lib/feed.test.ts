// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { expect, test } from 'vitest';
import type { Alert } from '../api/types';
import { makeAlert } from '../test/alert';
import { groupAlerts, keepUnchanged, subject } from './feed';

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
  const groups = groupAlerts(rows, 'app', order, now);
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
  const [g] = groupAlerts(rows, 'app', order, now);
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
  expect(groupAlerts(rows, 'app', order, now)[0]?.alertnames).toEqual([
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
  expect(groupAlerts(rows, 'app', order, now).map((g) => [g.title, ids(g.rows)])).toEqual([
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
  expect(groupAlerts(rows, 'app', order, now).map((g) => [g.title, ids(g.rows)])).toEqual([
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
  expect(groupAlerts(rows, 'app', order, now)).toHaveLength(2);
  expect(groupAlerts(rows, 'alert', order, now).map((g) => [g.title, ids(g.rows), g.alertnames])).toEqual([
    ['KubePodCrashLooping', [2, 1], [{ name: 'KubePodCrashLooping', count: 2 }]],
  ]);
  expect(groupAlerts(rows, 'none', order, now).map((g) => [g.title, ids(g.rows)])).toEqual([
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
  expect(groupAlerts(rows, 'alert', order, now).map((g) => [g.title, g.worst])).toEqual([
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
  expect(groupAlerts(rows, 'app', order, now).map((g) => g.worst)).toEqual(['warning']);
});

test('groupAlerts marks a group flapping when one alert started 3 times in 24 h', () => {
  const rows = [
    resolved(1, 60, 1, { fingerprint: 'same' }),
    resolved(2, 120, 2, { fingerprint: 'same' }),
    resolved(3, 180, 3, { fingerprint: 'same' }),
    makeAlert({ id: 10, fingerprint: 'other', starts_at: ago(200) }),
  ];
  expect(groupAlerts(rows, 'app', order, now)[0]?.flap).toEqual({ count: 3, usualMs: 120_000 });
});

// 31 deployments that broke once each are no flapping.
test('groupAlerts does not count different alerts as flapping', () => {
  const rows = Array.from({ length: 31 }, (_, i) =>
    makeAlert({ id: i, fingerprint: `f${i}`, starts_at: ago(i) }),
  );
  expect(groupAlerts(rows, 'alert', order, now)[0]?.flap).toBe(undefined);
});

test('groupAlerts does not count starts older than 24 h as flapping', () => {
  const rows = [
    ...Array.from({ length: 2 }, (_, i) => makeAlert({ id: 10 + i, fingerprint: 'same', starts_at: ago(10 + i) })),
    resolved(1, 25 * 60, 5, { fingerprint: 'same' }),
  ];
  const [g] = groupAlerts(rows, 'app', order, now);
  expect(g?.rows).toHaveLength(3);
  expect(g?.flap).toBe(undefined);
});

test('groupAlerts says usually 0 for a flapping group without resolved rows', () => {
  const rows = Array.from({ length: 10 }, (_, i) => makeAlert({ id: i, fingerprint: 'same', starts_at: ago(i) }));
  expect(groupAlerts(rows, 'app', order, now)[0]?.flap).toEqual({ count: 10, usualMs: 0 });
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

test('subject is what an alert is about, not the reporter of its metric', () => {
  const ksm = 'kube-state-metrics-7b54ff8f8d-tjdmh';
  const cases: [Record<string, string>, string, [string, string] | undefined][] = [
    [{ pod: 'api-1' }, 'worker-1', ['pod', 'api-1']],
    [{ exported_pod: 'api-1', pod: ksm }, '', ['pod', 'api-1']],
    [{ deployment: 'api', pod: ksm }, '', ['deployment', 'api']],
    [{ job_name: 'backup', pod: ksm }, 'worker-1', ['job_name', 'backup']],
    [{ deployment: 'api', pod: 'api-7b54ff8f8d-tjdmh' }, '', ['pod', 'api-7b54ff8f8d-tjdmh']],
    [{}, 'worker-1', ['node', 'worker-1']],
    [{}, '', undefined],
  ];
  for (const [labels, node, want] of cases) {
    expect(subject({ labels, node }), JSON.stringify(labels)).toEqual(want);
  }
});
