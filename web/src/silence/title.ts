// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import type { Matcher, Settings } from '../api/types';
import { appName, subject, workloadLabels } from '../lib/feed';
import { matcherText } from './Matchers';

// Title is a name with the words around it.
export type Title = { before: string; name: string; after: string };

// silenceTitle says what the silence with matchers mutes, or both silences of
// a deployment (halves): the alert and the object that equalities name, the
// object as an alert with these labels names it. A regex or a negation on a
// label of either is no name: it follows as it is written. The title leaves
// out the other matchers unless there is nothing to name, so it goes with
// their count.
export function silenceTitle([matchers = [], pods]: Matcher[][], settings: Settings, t: TFunction): Title {
  const labels: Record<string, string> = {};
  for (const m of matchers) {
    if (m.is_equal && !m.is_regex && m.value) {
      labels[m.name] = m.value;
    }
  }
  const appLabels = settings.app_labels ?? [];
  const told = ['alertname', 'namespace', 'pod', ...workloadLabels, 'node', ...appLabels];
  const raw = matchers
    .filter((m) => !labels[m.name] && told.some((l) => m.name === l || m.name === `exported_${l}`))
    .map(matcherText)
    .join(', ');

  // With an exported namespace the app is that of the exporter, as in own.
  const namespace = labels.exported_namespace || labels.namespace;
  const app = labels.exported_namespace ? undefined : appLabels.map((l) => labels[l]).find(Boolean);
  const [kind, bare] =
    subject({ labels, node: labels.node ?? '' }, settings.reporter_containers) ??
    (app ? ['app', app] : ['namespace', namespace]);
  const object = kind === 'node' || kind === 'namespace' ? bare : appName(bare, namespace);

  const kindName = t(`card.meta.${kind}`);
  const rest = raw && `, ${raw}`;
  if (labels.alertname) {
    const at = object && ` ${t([`silences.at.${kind}`, 'silences.at.workload'], { kind: kindName, name: object })}`;
    return { before: '', name: labels.alertname, after: (at ?? '') + rest };
  }
  if (object) {
    const whole = t(`silences.whole.${kind}`, { defaultValue: kindName });
    return { before: `${whole} `, name: object, after: (pods ? ` ${t('silences.andPods')}` : '') + rest };
  }
  return { before: '', name: matchers.map(matcherText).join(', '), after: '' };
}
