// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import type { Alert, Context, Earlier, LogView, PodsView, PodView, Summary, Terminated } from '../api/types';
import { unsilenced, usualFrom } from './feed';
import { formatDuration } from './format';
import { crashParts, deployNear } from './hint';

// Finding is one row of the card's findings: what it is about, and the fact.
export type Finding = { key: string; label: string; text: string };

// podSummary sums up the containers of p as the snapshot summary does its
// listed pods: the restarts, the last terminated reasons, the exit code and
// memory limit of the most recent termination, and the first container that
// waits to start (a crash loop is not one: the restarts tell it).
function podSummary(p: PodView): Summary {
  const at = (l: Terminated) => Date.parse(l.finished_at ?? '') || 0;
  let restarts = 0;
  const reasons: Record<string, number> = {};
  let last: Terminated | undefined;
  let limit: string | undefined;
  let waiting: Summary['waiting'];
  for (const c of p.containers ?? []) {
    restarts += c.restart_count;
    if (!waiting && c.state === 'waiting' && c.state_reason && c.state_reason !== 'CrashLoopBackOff') {
      waiting = { reason: c.state_reason, image: c.image };
    }
    const l = c.last_terminated;
    if (!l) {
      continue;
    }
    if (l.reason) {
      reasons[l.reason] = (reasons[l.reason] ?? 0) + 1;
    }
    if (!last || at(l) > at(last)) {
      last = l;
      limit = c.limits?.memory;
    }
  }
  return { restarts, reasons, exit_code: last?.exit_code, limit, waiting };
}

// Snap is what the snapshot of an alert tells beside its summary: its pods,
// absent until it loads, and which of them the alert is about, if one.
export type Snap = { pods?: PodsView; pod?: string };

// summaryFor is the summary of the alert's own pod when the snapshot has it,
// else h, of all the pods.
function summaryFor(h: Summary, { pods, pod }: Snap): { s: Summary; own: boolean } {
  const p = pod && pods?.pods.find((x) => x.name === pod);
  return p ? { s: podSummary(p), own: true } : { s: h, own: false };
}

// ended are the reasons of the containers of pod, else of all the pods of the
// snapshot, that ended in failure and stay so, as those of a job: no restart
// counts them. Undefined until the pods load.
function ended({ pods }: Snap, pod?: string): string[] | undefined {
  const reasons = pods?.pods
    .filter((p) => !pod || p.name === pod)
    .flatMap((p) => p.containers ?? [])
    .flatMap((c) => (c.state === 'terminated' && c.state_reason && c.state_reason !== 'Completed' ? [c.state_reason] : []));
  return reasons && [...new Set(reasons)];
}

// waits tells that what the alert with the summary h is about waits to start
// and never ran: it has no log.
export function waits(h: Summary | undefined, snap: Snap): boolean {
  const s = h && summaryFor(h, snap).s;
  return !!s?.waiting && !s.restarts;
}

// notStarted is why the pod of the alert with the summary h never started, if it
// did not: undefined too while the snapshot does not have that pod, as the summary
// may tell of another. For an alert that names no pod, why any of them waits.
export function notStarted(h: Summary | undefined, snap: Snap): string | undefined {
  const { s, own } = summaryFor(h ?? {}, snap);
  return (own ? waits(h, snap) : !snap.pod) ? s.waiting?.reason : undefined;
}

// The findings that are as old as the snapshot; the others are of now.
const ofSnapshot = new Set(['crash', 'waiting', 'limit', 'deploy', 'endpoints', 'node']);

// fromSnapshot tells whether one of rows comes from the snapshot.
export function fromSnapshot(rows: Finding[]): boolean {
  return rows.some((r) => ofSnapshot.has(r.key));
}

// usually words how long the earlier firings e lasted, once enough of them
// ended to tell.
export function usually(e: Earlier, t: TFunction): string[] {
  return (e.resolved ?? 0) >= usualFrom && e.median_seconds
    ? [t('card.usually', { duration: formatDuration(e.median_seconds * 1000) })]
    : [];
}

// findings are the facts the card leads with, from the snapshot summary of a,
// its snapshot and its context ctx (absent until it loads): its crash, a
// container waiting to start, the memory limit, a deploy near its start, the
// endpoints, the node, its earlier firings and that a firing alert is not
// silenced, in that order. The crash, the wait and the limit are of the pod
// of a when the snapshot has it, else of all the pods the summary counted, or
// of the first 500 when the API server had more. A row without data is left
// out.
export function findings(a: Alert, ctx: Context | undefined, t: TFunction, snap: Snap = {}): Finding[] {
  const rows: Finding[] = [];
  const add = (key: string, text: string | undefined) => {
    if (text) {
      rows.push({ key, label: t(`findings.label.${key}`), text });
    }
  };
  const h = a.hint;
  // Without a target the snapshot section tells why.
  if (h && !h.no_target) {
    const found = (h.pods ?? 0) > 0;
    const { s, own } = summaryFor(h, snap);
    // A cut list saw only its first pods: no claim about all of them.
    const first = !own && h.more_pods ? t('hint.firstPods') : undefined;
    const all = first ? [first] : !own && (h.pods ?? 0) > 1 ? [t('findings.allPods')] : [];
    const restarts = crashParts(s, t);
    const failed = ended(snap, own ? snap.pod : undefined);
    const crash = restarts.length ? restarts : (failed ?? []);
    // Without a crash the pods must have loaded to say so.
    const none = first ?? (failed && t('findings.no'));
    const w = s.waiting;
    // A pod that waits to start has not crashed either, the wait tells it.
    add('crash', crash.length ? [...crash, ...all].join(', ') : found && !w ? none : undefined);
    add(
      'waiting',
      w && [w.image ? t('findings.waiting', { reason: w.reason, image: w.image }) : w.reason, ...all].join(', '),
    );
    add('limit', s.limit);
    const d = deployNear(h, a.starts_at);
    add(
      'deploy',
      d
        ? t(d.before ? 'findings.before' : 'findings.after', { time: d.time }) + (d.change ? ` (${d.change})` : '')
        : // A job rolls nothing out, and the rollouts of a workload may be unread.
          h.rollout_at
          ? t('findings.noDeploy')
          : undefined,
    );
    const e = h.endpoints;
    add('endpoints', e && e.ready < e.total ? t('findings.ready', { ready: e.ready, total: e.total }) : undefined);
    add('node', h.node_conditions?.join(', '));
  }
  const e = ctx?.earlier;
  add('earlier', e?.count ? [t('findings.times', { count: e.count }), ...usually(e, t)].join(', ') : undefined);
  // Who silenced it until when is at the top of the card, with its actions.
  if (unsilenced(a)) {
    add('silenced', t('findings.no'));
  }
  return rows;
}

// logTail is the end of the log of a snapshot that the alert is about: the
// first of its pod, and of its container when it names one, else the first
// log. Its last n lines that are not blank, titled by their count, its pod and
// container, and whether it is of the previous run or of another pod than the
// alert's. own is whether it is of the alert's pod. Undefined without one.
export function logTail(
  logs: LogView[] | undefined,
  { pod, container }: { pod?: string; container?: string },
  t: TFunction,
  n = 10,
): { title: string; lines: string[]; own: boolean } | undefined {
  const l = logs?.find((x) => x.pod === pod && (!container || x.container === container)) ?? logs?.[0];
  const lines = l?.text.split('\n').filter((s) => s.trim()) ?? [];
  if (!l || !lines.length) {
    return undefined;
  }
  const tail = lines.slice(-n);
  const title = [
    t('findings.tail', { count: tail.length, log: `${l.pod}/${l.container}` }),
    ...(l.previous ? [t('findings.previous')] : []),
    // An alert without a pod is about none of them.
    ...(pod && l.pod !== pod ? [t('findings.otherPod')] : []),
  ];
  return { title: title.join(', '), lines: tail, own: l.pod === pod };
}
