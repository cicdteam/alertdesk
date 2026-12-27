// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import type { Matcher, Settings, Silence } from '../api/types';
import { appName, subject, workloadLabels } from '../lib/feed';
import { matcherText } from './Matchers';

// Title is a name with the words around it.
export type Title = { before: string; name: string; after: string };

// Muted is what a title is made of.
type Muted = Pick<Silence, 'source' | 'cluster' | 'matchers'>;

// Row is one silence, or the two of a deployment as halves has them.
type Row = [Muted, ...Muted[]];

// written is texts as a title goes on with them.
const written = (texts: string[]) => texts.map((text) => `, ${text}`).join('');

// silenceTitle says what a row mutes: the alert and the object that equalities
// name, the object as an alert with these labels names it. A regex or a
// negation on a label of either is no name: it follows as it is written. Next
// to an alert the title leaves out the other matchers, so it goes with their
// count. Without one they all follow, else it would read wider than the silence.
export function silenceTitle([{ cluster, matchers }, pods]: Row, settings: Settings, t: TFunction): Title {
  const names = (m: Matcher) => m.is_equal && !m.is_regex && m.value !== '';
  const labels = Object.fromEntries(matchers.filter(names).map((m) => [m.name, m.value]));

  // from is the label that tells l of what is silenced, as own reads them.
  const from = (l: string) => (labels[`exported_${l}`] ? `exported_${l}` : l);
  const namespace = labels[from('namespace')];
  const appLabels = settings.app_labels ?? [];
  // With an exported namespace the app is that of the exporter, as in own.
  const app = labels.exported_namespace ? undefined : appLabels.find((l) => labels[l]);
  // Next to an alert the other matchers go unsaid, so the node is the one it is
  // about, not that of its exporter.
  const node = labels[labels.alertname ? from('node') : 'node'] ?? '';
  const [kind, bare] =
    subject({ labels, node }, settings.reporter_containers) ??
    (app ? ['app', labels[app]] : ['namespace', namespace]);
  const object = kind === 'node' || kind === 'namespace' ? bare : appName(bare, namespace);

  const kindName = t(`card.meta.${kind}`);
  if (labels.alertname) {
    const at = object && ` ${t([`silences.at.${kind}`, 'silences.at.workload'], { kind: kindName, name: object })}`;
    const told = ['alertname', 'namespace', 'pod', ...workloadLabels, 'node', ...appLabels];
    const raw = matchers.filter((m) => !labels[m.name] && told.some((l) => m.name === l || m.name === `exported_${l}`));
    return { before: '', name: labels.alertname, after: (at ?? '') + written(raw.map(matcherText)) };
  }
  if (object) {
    const taken = kind === 'node' ? ['node'] : [kind === 'app' ? app : from(kind), from('namespace')];
    // The column tells the cluster. The page does not know which labels do:
    // in a pair it is all but the namespace and the deployment, else only
    // "cluster" counts, since another label may have the same value by chance.
    // A value that the config maps to another cluster name is written out, as
    // is a cluster label of another name: true, only longer.
    const ofColumn = (m: Matcher) => m.value === cluster && (pods || m.name === 'cluster');
    const said = (m: Matcher) => names(m) && (ofColumn(m) || (taken.includes(m.name) && m.value === labels[m.name]));
    const whole = t(`silences.whole.${kind}`, { defaultValue: kindName });
    const rest = written(matchers.filter((m) => !said(m)).map(matcherText));
    return { before: `${whole} `, name: object, after: (pods ? ` ${t('silences.andPods')}` : '') + rest };
  }
  return { before: '', name: matchers.map(matcherText).join(', '), after: '' };
}

// scrapeLabels say where a metric was scraped from, seldom what is silenced.
const scrapeLabels = ['instance', 'job', 'pod', 'container', 'endpoint', 'service'];

// differences is what tells silences with the same title apart, by the texts
// of the conditions of each and their labels: those on the one label that
// differs in all of them, the shortest, else all that not every one has. Those
// with the same conditions count as one: nothing tells them apart.
function differences(rows: Map<string, string>[]): string[] {
  const kinds = new Set(rows.map((row) => JSON.stringify([...row.keys()].sort()))).size;
  const [best] = [...new Set(rows.flatMap((row) => [...row.values()]))]
    .sort() // of two as good the first by name, whatever the order of the matchers
    .map((label) => ({
      scrape: Number(scrapeLabels.includes(label)),
      added: rows.map((row) => written([...row.keys()].filter((text) => row.get(text) === label).sort())),
    }))
    .filter(({ added }) => kinds > 1 && new Set(added).size === kinds)
    .sort((a, b) => a.scrape - b.scrape || a.added.join('').length - b.added.join('').length);
  return best?.added ?? rows.map((row) => written([...row.keys()].filter((text) => !rows.every((r) => r.has(text))).sort()));
}

// titledRows gives each of rows, all the page has, its silenceTitle. Those
// that read the same in one cluster go on with what tells them apart, if
// anything does.
export function titledRows<R extends Row>(rows: R[], settings: Settings, t: TFunction) {
  const titled = rows.map((row) => ({ row, title: silenceTitle(row, settings, t) }));
  const groups = Map.groupBy(titled, ({ row: [s], title }) =>
    JSON.stringify([s.cluster || s.source, title.before + title.name + title.after]),
  );
  for (const group of groups.values()) {
    if (group.length > 1) {
      const added = differences(
        group.map(({ row }) => new Map(row.flatMap((s) => s.matchers.map((m) => [matcherText(m), m.name] as const)))),
      );
      group.forEach(({ title }, i) => (title.after += added[i] ?? ''));
    }
  }
  return titled;
}
