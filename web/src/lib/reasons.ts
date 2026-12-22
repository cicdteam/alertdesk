// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import type { OwnerView, TargetView } from '../api/types';

// The reasons internal/snapshot gives for no target, a skipped or failed
// snapshot and a part it could not read, and the statuses of such a part,
// by their key under "reason".
const known: Record<string, string> = {
  'not found': 'notFound',
  'no access': 'noAccess',
  unauthorized: 'unauthorized',
  'no pods found': 'noPods',
  'no target in labels': 'noTargetInLabels',
  'instance is not a node': 'notNode',
  'workload selector uses matchExpressions': 'selectorExpressions',
  'service has no selector': 'serviceNoSelector',
  'more than 20 pods in namespace': 'bigNamespace',
  'pods have different owners': 'differentOwners',
  'route not found': 'routeNotFound',
  'route rule has no service backends': 'routeNoBackends',
  excluded: 'excluded',
  'excluded namespace': 'excluded',
  policy: 'policy',
  'no Kubernetes access configured': 'notConfigured',
  'no Kubernetes client for the cluster': 'noClient',
  'not taken before the deadline (queue backlog)': 'deadline',
  'internal error': 'internal',
  'request budget exhausted': 'budget',
  'resolving target: request budget exhausted': 'budget',
  budget: 'budget',
  forbidden: 'forbidden',
  not_found: 'partNotFound',
};

// The reasons that carry a value.
const patterns: [RegExp, string][] = [
  [/^route has no rule (\d+)$/, 'routeNoRule'],
  [/^invalid label (\S+)$/, 'invalidLabel'],
];

// reasonText words raw, a reason of internal/snapshot. One it has no words
// for reads "snapshot not taken" and comes back as raw, for a title.
export function reasonText(raw: string, t: TFunction): { text: string; raw?: string } {
  const key = known[raw];
  if (key) {
    return { text: t(`reason.${key}`) };
  }
  for (const [re, k] of patterns) {
    const m = re.exec(raw);
    if (m) {
      return { text: t(`reason.${k}`, { value: m[1] }) };
    }
  }
  return { text: t('reason.unknown'), raw };
}

// These say in their words already that there is no target.
const saysNoTarget = new Set(['not found', 'no target in labels']);

// noTargetText words raw, why a snapshot has no target: "no target:" and
// the reason; the reason alone when it says so itself; only "snapshot not
// taken", raw kept, for one without words.
export function noTargetText(raw: string, t: TFunction): { text: string; raw?: string } {
  const r = reasonText(raw, t);
  return r.raw || saysNoTarget.has(raw) ? r : { text: t('hint.noTarget', { reason: r.text }) };
}

// These come from the labels of the alert or from how the object is made:
// looking again finds the same.
const lasting = new Set([
  'no target in labels',
  'instance is not a node',
  'workload selector uses matchExpressions',
  'service has no selector',
  'route rule has no service backends',
]);

// mayFindTarget tells whether a snapshot that found no target for the reason
// raw may find one when taken again.
export function mayFindTarget(raw: string | undefined): boolean {
  return !lasting.has(raw ?? '');
}

// targetLine says in words what the snapshot of an alert with labels, about
// the pod own if one, looked at and by which of its labels. Alerts about the
// pods of one owner, and about the owner itself, share a snapshot: when it was
// taken by a pod other than own, it says that instead. An alert without a pod
// is about the owner: no pod of it is another's. Empty without a target.
export function targetLine(
  tg: TargetView,
  owner: OwnerView | undefined,
  labels: Record<string, string>,
  own: string | undefined,
  t: TFunction,
): string {
  if (tg.kind === 'none') {
    return '';
  }
  const name = [tg.namespace, tg.name].filter(Boolean).join('/');
  const pod = tg.focus || (tg.kind === 'pod' ? tg.name : undefined);
  if (pod && own && pod !== own) {
    const w = owner?.workload;
    const by = [tg.namespace, pod].filter(Boolean).join('/');
    return w ? t('snapshot.shared', { owner: `${w.kind} ${w.name}`, pod: by }) : t('snapshot.sharedPod', { pod: by });
  }
  // "pods app=checkout in shop (label app)", "pod shop/p1 (labels namespace, pod)"
  const why = /^(.*) \((?:labels?|override) ([^()]*)\)$/.exec(tg.why ?? '');
  const what =
    tg.kind === 'workload'
      ? `${tg.workload_kind} ${name}`
      : t(`snapshot.kind.${tg.kind}`, {
          name,
          namespace: tg.namespace,
          kind: tg.workload_kind,
          rule: tg.route_rule,
          selector: /^pods (.*) in /.exec(why?.[1] ?? '')?.[1],
          defaultValue: `${tg.kind} ${name}`,
        });
  // The labels of another alert that shares the snapshot are not this one's:
  // none is named then, as a part of them would not tell why.
  const all = why?.[2]?.split(', ') ?? [];
  const names = all.every((n) => labels[n]) ? all : [];
  const by =
    names.length > 1
      ? t('snapshot.byLabels', { a: names[0], b: names[1] })
      : names.length && t('snapshot.byLabel', { name: names[0] });
  return t('snapshot.target', { target: what }) + (by ? ` (${by})` : '');
}
