// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { Alert } from '../api/types';
import type { FeedFilters } from './feedUrl';
import { bucket, rank } from './severity';

export type GroupMode = NonNullable<FeedFilters['group']>;

// Group is one header row of the feed and the alerts under it.
export type Group = {
  key: string;
  title: string; // app mode: appName, else the node; other modes: the alertname
  alertnames: { name: string; count: number }[]; // most rows first, then by name
  rows: Alert[]; // firing first, then newest starts_at first
  firing: number;
  resolved: number;
  worst: string; // bucket of the most severe row, of equal rank a known one
  latest: string; // newest starts_at of the rows
  // of its alert that started most often in 24 h: the starts, their median duration
  flap?: { count: number; usualMs: number };
};

const dayMs = 86_400_000;
const flapStarts = 3;

// appName is app in its namespace, "namespace/app": the same app name in
// another namespace is another app. "" without app.
export function appName(app: string | undefined, namespace?: string): string {
  return app ? [namespace, app].filter(Boolean).join('/') : '';
}

// key is the group of a in mode: app = namespace, app and cluster (node and
// cluster when there is no app), every alertname; alert = alertname; none =
// the row itself.
function key(a: Alert, mode: GroupMode): string {
  if (mode === 'none') {
    return String(a.id);
  }
  if (mode === 'alert') {
    return JSON.stringify([a.alertname]);
  }
  return JSON.stringify(a.app ? [a.labels.namespace ?? '', a.app, a.cluster] : [a.node, a.cluster]);
}

// alertnames counts the alertnames of rows, most rows first, then by name.
function alertnames(rows: Alert[]): Group['alertnames'] {
  const n = new Map<string, number>();
  rows.forEach((a) => n.set(a.alertname, (n.get(a.alertname) ?? 0) + 1));
  return [...n]
    .map(([name, count]) => ({ name, count }))
    .sort((a, b) => b.count - a.count || a.name.localeCompare(b.name));
}

// median of sorted numbers, 0 for none.
function median(sorted: number[]): number {
  const m = sorted.length >> 1;
  const hi = sorted[m] ?? 0;
  return sorted.length % 2 ? hi : ((sorted[m - 1] ?? 0) + hi) / 2;
}

function group(key: string, rows: Alert[], mode: GroupMode, order: string[], now: Date): Group {
  // Firing first: an open group shows only its first rows.
  rows.sort(
    (a, b) =>
      Number(b.status === 'firing') - Number(a.status === 'firing') ||
      Date.parse(b.starts_at) - Date.parse(a.starts_at) ||
      b.id - a.id,
  );
  const firing = rows.filter((a) => a.status === 'firing').length;
  // Of equal rank a known severity is the worst: "?" ranks as warning.
  const worst = rows
    .map((a) => bucket(a.severity, order))
    .reduce((w, s) => (rank(s, order) < rank(w, order) || (rank(s, order) === rank(w, order) && w === '?') ? s : w));
  const [first] = rows;
  const g: Group = {
    key,
    title:
      (mode === 'app' ? first && (appName(first.app, first.labels.namespace) || first.node) : first?.alertname) ?? '',
    alertnames: alertnames(rows),
    rows,
    firing,
    resolved: rows.length - firing,
    worst,
    latest: rows.map((a) => a.starts_at).reduce((l, s) => (Date.parse(s) > Date.parse(l) ? s : l)),
  };
  // Many alerts that started once each are no flapping: the same one must
  // have started again.
  const starts = new Map<string, Alert[]>();
  for (const a of rows.filter((r) => now.getTime() - Date.parse(r.starts_at) <= dayMs)) {
    const k = JSON.stringify([a.source, a.fingerprint]);
    starts.set(k, [...(starts.get(k) ?? []), a]);
  }
  const most = [...starts.values()].reduce<Alert[]>((m, s) => (s.length > m.length ? s : m), []);
  if (most.length >= flapStarts) {
    const lasted = most
      .filter((a) => a.status === 'resolved' && a.ends_at)
      .map((a) => Date.parse(a.ends_at ?? '') - Date.parse(a.starts_at))
      .sort((x, y) => x - y);
    g.flap = { count: most.length, usualMs: median(lasted) };
  }
  return g;
}

// groupAlerts groups rows for the feed: groups with firing rows first, then
// by the rank of their worst severity, then by their newest start.
export function groupAlerts(rows: Alert[], mode: GroupMode, order: string[], now: Date): Group[] {
  const byKey = new Map<string, Alert[]>();
  for (const a of rows) {
    const k = key(a, mode);
    const rs = byKey.get(k);
    if (rs) {
      rs.push(a);
    } else {
      byKey.set(k, [a]);
    }
  }
  return [...byKey]
    .map(([k, rs]) => group(k, rs, mode, order, now))
    .sort(
      (a, b) =>
        Number(b.firing > 0) - Number(a.firing > 0) ||
        rank(a.worst, order) - rank(b.worst, order) ||
        Date.parse(b.latest) - Date.parse(a.latest),
    );
}

// keepUnchanged is next with each alert that did not change replaced by its
// object in prev, so that memoized rows skip it. The snapshot worker sets
// snapshot_status and hint without touching updated_at, so they count too.
export function keepUnchanged(prev: Alert[], next: Alert[]): Alert[] {
  const byID = new Map(prev.map((a) => [a.id, a]));
  return next.map((a) => {
    const p = byID.get(a.id);
    return p &&
      p.updated_at === a.updated_at &&
      p.snapshot_status === a.snapshot_status &&
      JSON.stringify(p.hint) === JSON.stringify(a.hint)
      ? p
      : a;
  });
}

const workloadLabels = ['deployment', 'statefulset', 'daemonset', 'job_name', 'horizontalpodautoscaler'];

// subject is the label and the name of what a is about: its pod, workload or
// node. A pod next to a workload that is not its own is the reporter of the
// metric, such as kube-state-metrics.
export function subject(a: Pick<Alert, 'labels' | 'node'>): [string, string] | undefined {
  const { exported_pod, pod } = a.labels;
  if (exported_pod) {
    return ['pod', exported_pod];
  }
  const kind = workloadLabels.find((k) => a.labels[k]);
  const workload = kind && a.labels[kind];
  if (kind && workload && !pod?.startsWith(`${workload}-`)) {
    return [kind, workload];
  }
  if (pod) {
    return ['pod', pod];
  }
  return a.node ? ['node', a.node] : undefined;
}

// ownPod is the pod the alert with labels is about, if it is about one: not
// the reporter of its metric.
export function ownPod(labels: Record<string, string>): string | undefined {
  const [kind, name] = subject({ labels, node: '' }) ?? [];
  return kind === 'pod' ? name : undefined;
}
