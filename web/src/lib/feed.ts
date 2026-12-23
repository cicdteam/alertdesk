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
  // of its alert that started most often in 24 h: how often, and how long its
  // rows here lasted by the median, 0 for too few to tell
  flap?: { count: number; usualMs: number };
};

// usualFrom is how many firings that ended tell what is usual.
export const usualFrom = 3;

// unsilenced tells whether a fires and no silence mutes it yet.
export const unsilenced = (a: Pick<Alert, 'status' | 'silenced_by'>) => a.status === 'firing' && !a.silenced_by.length;

// flapping is how often a started in the last 24 h when that is flapping,
// else 0.
export function flapping(a: Pick<Alert, 'starts_24h'>): number {
  return a.starts_24h >= 3 ? a.starts_24h : 0;
}

// lateMs is how long after it was last seen an alert may be closed and still
// have ended about then. The store reads it the same way (EarlierStats).
// ponytail: a fixed limit, well over the default poll_grace; with a grace
// above it a polled alert is only "last seen", which holds too.
const lateMs = 15 * 60_000;

// endKnown is false for a resolved alert whose ends_at only says when it was
// last seen: its source left the config, or was silent until long after that,
// while the alert may have gone on.
export function endKnown(a: Pick<Alert, 'resolved_by' | 'ends_at' | 'updated_at'>): boolean {
  const late = Date.parse(a.updated_at) - Date.parse(a.ends_at ?? a.updated_at) > lateMs;
  return a.resolved_by !== 'source_removed' && (a.resolved_by === 'am' || !late);
}

// appName is app in its namespace, "namespace/app": the same app name in
// another namespace is another app. "" without app.
export function appName(app: string | undefined, namespace?: string): string {
  return app ? [namespace, app].filter(Boolean).join('/') : '';
}

// titled is title, the words of an alert, after what it is about, unless they
// have its name already: "Pod is crash looping" fits any app. Only a whole
// name counts: "api" is no part of "rapid", nor the app of "api-gateway".
export function titled(title: string, about = '', name = about): string {
  const whole = new RegExp(`(?<![\\w-])${name.replace(/[^\w-]/g, '\\$&')}(?![\\w-])`);
  return about && !whole.test(title) ? `${about}: ${title}` : title;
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

function group(key: string, rows: Alert[], mode: GroupMode, order: string[]): Group {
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
  const most = rows.reduce((m, a) => (flapping(a) > flapping(m) ? a : m));
  if (flapping(most)) {
    const lasted = rows
      .filter((a) => a.fingerprint === most.fingerprint && a.source === most.source && a.ends_at && endKnown(a))
      .map((a) => Date.parse(a.ends_at ?? '') - Date.parse(a.starts_at))
      .sort((x, y) => x - y);
    g.flap = { count: flapping(most), usualMs: lasted.length >= usualFrom ? median(lasted) : 0 };
  }
  return g;
}

// groupAlerts groups rows for the feed: groups with firing rows first, then
// by the rank of their worst severity, then by their newest start.
export function groupAlerts(rows: Alert[], mode: GroupMode, order: string[]): Group[] {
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
    .map(([k, rs]) => group(k, rs, mode, order))
    .sort(
      (a, b) =>
        Number(b.firing > 0) - Number(a.firing > 0) ||
        rank(a.worst, order) - rank(b.worst, order) ||
        Date.parse(b.latest) - Date.parse(a.latest),
    );
}

// keepUnchanged is next with each alert that did not change replaced by its
// object in prev, so that memoized rows skip it. The snapshot worker sets
// snapshot_status and hint without touching updated_at, and other rows make
// an alert flapping, so they count too.
export function keepUnchanged(prev: Alert[], next: Alert[]): Alert[] {
  const byID = new Map(prev.map((a) => [a.id, a]));
  return next.map((a) => {
    const p = byID.get(a.id);
    return p &&
      p.updated_at === a.updated_at &&
      p.snapshot_status === a.snapshot_status &&
      flapping(p) === flapping(a) &&
      JSON.stringify(p.hint) === JSON.stringify(a.hint)
      ? p
      : a;
  });
}

export const workloadLabels = ['deployment', 'statefulset', 'daemonset', 'job_name', 'horizontalpodautoscaler'];

// own is the pod and the container the alert with labels is about, read as
// the snapshot planner reads them (internal/snapshot/plan.go): with a reporter
// container (reporters, from the settings) or an exported namespace, pod and
// container are of what reported the metric, such as kube-state-metrics, and
// only exported_pod and exported_container are the alert's.
export function own(
  labels: Record<string, string>,
  reporters: string[] | undefined,
): { pod?: string; container?: string } {
  const { container, namespace } = labels;
  const reported =
    !!labels.exported_namespace ||
    !!reporters?.some((r) => r === container || r === `${namespace}/${container}`);
  const val = (name: string) => labels[`exported_${name}`] || (reported ? undefined : labels[name]);
  return { pod: val('pod'), container: val('container') };
}

// subject is the label and the name of what a is about: its pod, else its
// workload, else its node. Next to a node the name of its pod tells an exporter
// too: such an alert may not name the container.
export function subject(
  a: Pick<Alert, 'labels' | 'node'>,
  reporters: string[] | undefined,
): [string, string] | undefined {
  const { pod } = own(a.labels, reporters);
  if (pod && !(a.labels.node && pod.includes('kube-state-metrics'))) {
    return ['pod', pod];
  }
  for (const kind of workloadLabels) {
    const name = a.labels[`exported_${kind}`] || a.labels[kind];
    if (name) {
      return [kind, name];
    }
  }
  return a.node ? ['node', a.node] : undefined;
}
