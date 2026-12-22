// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import type { Alert, Context, LogView, PodsView, PodView, Summary, Terminated } from '../api/types';
import { formatDuration, formatTime } from './format';
import { ownPod } from './feed';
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

// findings are the facts the card leads with, from the snapshot summary of a,
// the pods of its snapshot (absent until it loads) and its context ctx (absent
// until it loads): its crash, a container waiting to start, the memory limit,
// a deploy near its start, the endpoints, the node, its earlier firings and
// that a firing alert is not silenced, in that order. The crash, the wait and
// the limit are of the pod of a when pods have it, else of all the pods the
// summary counted, or of the first 500 when the API server had more. A row
// without data is left out. The crash says as of when: takenAt, the time of
// the snapshot.
export function findings(
  a: Alert,
  ctx: Context | undefined,
  t: TFunction,
  pods?: PodsView,
  takenAt?: string,
): Finding[] {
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
    const name = ownPod(a.labels);
    const own = pods?.pods.find((p) => p.name === name);
    const s = own ? podSummary(own) : h;
    // A cut list saw only its first pods: no claim about all of them.
    const first = !own && h.more_pods ? t('hint.firstPods') : undefined;
    const all = first ? [first] : !own && (h.pods ?? 0) > 1 ? [t('findings.allPods')] : [];
    const crash = crashParts(s, t);
    const w = s.waiting;
    // A pod that waits to start has not crashed either, the wait tells it.
    add('crash', crash.length
        ? [...crash, ...all].join(', ') + (takenAt ? ` (${t('findings.asOf', { time: formatTime(takenAt) })})` : '')
        : found && !w ? (first ?? t('findings.no')) : undefined);
    add(
      'waiting',
      w && [w.image ? t('findings.waiting', { reason: w.reason, image: w.image }) : w.reason, ...all].join(', '),
    );
    add('limit', s.limit);
    const d = deployNear(h, a.starts_at);
    add(
      'deploy',
      d
        ? t(d.before ? 'findings.before' : 'findings.after', { min: d.min }) + (d.change ? ` (${d.change})` : '')
        : found
          ? t('findings.noDeploy')
          : undefined,
    );
    const e = h.endpoints;
    add('endpoints', e && e.ready < e.total ? t('findings.ready', { ready: e.ready, total: e.total }) : undefined);
    add('node', h.node_conditions?.join(', '));
  }
  const e = ctx?.earlier;
  add(
    'earlier',
    e?.count
      ? [
          t('findings.times', { count: e.count }),
          ...(e.median_seconds && e.count >= usualFrom ? [t('card.usually', { duration: formatDuration(e.median_seconds * 1000) })] : []),
        ].join(', ')
      : undefined,
  );
  // Who silenced it until when is at the top of the card, with its actions.
  if (a.status === 'firing' && !a.silenced_by.length) {
    add('silenced', t('findings.no'));
  }
  return rows;
}

// usualFrom is how many earlier firings tell what is usual.
export const usualFrom = 3;

// logTail is the end of the log of a snapshot that the alert with labels is
// about: the first of its pod (exported_pod of a reporter's alert, else pod)
// and of its container when it names one, else the first log. Its last n
// lines that are not blank, titled by their count, its pod and container,
// and whether it is of the previous run or of another pod than the alert's.
// own is whether it is of the alert's pod. Undefined without one.
export function logTail(
  logs: LogView[] | undefined,
  labels: Record<string, string>,
  t: TFunction,
  n = 10,
): { title: string; lines: string[]; own: boolean } | undefined {
  const pod = ownPod(labels);
  const { container } = labels;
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
