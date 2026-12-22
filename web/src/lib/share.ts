// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import type { Alert } from '../api/types';
import { appName, endKnown } from './feed';
import { feedUrl, ranges, type FeedFilters } from './feedUrl';
import { formatDuration, formatTime } from './format';
import { hintParts } from './hint';

// where tells where a fires: its cluster and its app in its namespace, else
// its node, else its namespace, joined by sep.
export function where(a: Alert, sep: string): string {
  return [a.cluster, appName(a.app, a.labels.namespace) || a.node || a.labels.namespace].filter(Boolean).join(sep);
}

// endText words the end of the resolved alert a: how long it lasted and until
// when, or when it was last seen for one whose end is not known.
export function endText(a: Alert, t: TFunction, now = new Date()): string {
  const end = a.ends_at ?? a.last_seen_at;
  if (!endKnown(a)) {
    return t('feed.lastSeen', { time: formatTime(end, now) });
  }
  const duration = formatDuration(Date.parse(end) - Date.parse(a.starts_at));
  return t('feed.lasted', { duration, time: formatTime(end, now) });
}

// shareAlertText is the line to paste into a chat about a: how bad it is, what
// fires where, since when (a duration would be wrong once read later) and
// why, and url.
export function shareAlertText(a: Alert, url: string, now: Date, t: TFunction): string {
  const at = where(a, '/');
  const severity = a.severity || '?';
  if (a.status === 'firing') {
    const why = hintParts(a.hint, a.starts_at, t).join(', ');
    const time = formatTime(a.starts_at, now);
    return t('share.firing', { severity, alertname: a.alertname, where: at, time, why: why && `, ${why}`, url });
  }
  const lasted = formatDuration(Date.parse(a.ends_at ?? '') - Date.parse(a.starts_at));
  return t('share.resolved', { severity, alertname: a.alertname, where: at, duration: lasted, url });
}

// startedText words the start window of f ("started 14:28 - 14:58"), the
// end dated against the start; undefined without one.
export function startedText(f: FeedFilters, t: TFunction): string | undefined {
  const { started_from: from, started_to: to } = f;
  if (from && to) {
    return t('feed.started', { from: formatTime(from), to: formatTime(to, new Date(from)) });
  }
  if (from) {
    return t('feed.startedSince', { from: formatTime(from) });
  }
  return to ? t('feed.startedBefore', { to: formatTime(to) }) : undefined;
}

// FilterPart is one filter of the feed: its name and value as a chip and the
// share text show it, the patch that removes it, and whether the filter bar
// has a control for it (a select, an input, checkboxes).
export type FilterPart = { name: string; value: string; remove: FeedFilters; control: boolean };

// filterParts are the filters of f in the order of its URL. The app names
// its namespace and goes with it; the default period is no filter.
export function filterParts(f: FeedFilters, t: TFunction): FilterPart[] {
  const parts: FilterPart[] = [];
  const add = (name: string, value: string | undefined, remove: FeedFilters, control = false) => {
    if (value) {
      parts.push({ name, value, remove, control });
    }
  };
  const labels = Object.entries(f.labels ?? {});
  const without = (name: string) => ({ labels: Object.fromEntries(labels.filter(([k]) => k !== name)) });
  add('source', f.source, { source: undefined });
  add('cluster', f.cluster, { cluster: undefined }, true);
  add('app', appName(f.app, f.labels?.namespace), { app: undefined, ...without('namespace') });
  add('alertname', f.alertname, { alertname: undefined });
  add('node', f.node, { node: undefined }, true);
  add('fingerprint', f.fingerprint, { fingerprint: undefined });
  add('status', f.status, { status: undefined }, true);
  add('severity', f.severity?.join('|'), { severity: undefined }, true);
  add('q', f.q, { q: undefined }, true);
  labels.filter(([k]) => !(f.app && k === 'namespace')).forEach(([k, v]) => add(k, v, without(k)));
  add('started', startedText(f, t), { started_from: undefined, started_to: undefined }, true);
  // The period as the select words it: a window, else a range but the default.
  const range =
    f.from || f.to
      ? t('feed.window', { from: f.from ? formatTime(f.from) : '', to: f.to ? formatTime(f.to) : '' })
      : f.range && f.range !== '24h'
        ? formatDuration(ranges[f.range])
        : undefined;
  add('range', range, { range: undefined, from: undefined, to: undefined }, true);
  return parts;
}

// partText words p as "name=value"; the start window names itself.
export function partText(p: FilterPart): string {
  return p.name === 'started' ? p.value : `${p.name}=${p.value}`;
}

// fixedWindow is the window of the feed showing f at now: a relative range
// becomes the window it covers, so a link shows what the sender saw. A start
// window alone stands for itself: no window then.
function fixedWindow(f: FeedFilters, now: Date): { from?: string; to?: string } {
  const relative = !f.from && !f.to;
  if (relative && !f.range && (f.started_from || f.started_to)) {
    return {};
  }
  const from = relative ? new Date(now.getTime() - ranges[f.range ?? '24h']).toISOString() : f.from;
  return { from, to: f.to || now.toISOString() };
}

// shareFeedUrl is the link on origin to the feed showing f, over its window
// at now.
export function shareFeedUrl(f: FeedFilters, origin: string, now: Date): string {
  const { from, to } = fixedWindow(f, now);
  return origin + feedUrl({ ...f, range: undefined, from, to });
}

// shareFeedText is the line to paste into a chat about the feed showing f:
// its filters, whether it shows the silenced and the inhibited alerts, and
// shareFeedUrl.
export function shareFeedText(f: FeedFilters, origin: string, now: Date, t: TFunction): string {
  const { from, to } = fixedWindow(f, now);
  // The window follows the filters.
  const parts = filterParts(f, t)
    .filter((p) => p.name !== 'range')
    .map(partText);
  if (f.silenced) {
    parts.push(t('share.silenced'));
  }
  if (f.inhibited) {
    parts.push(t('share.inhibited'));
  }
  const url = shareFeedUrl(f, origin, now);
  if (!to) {
    return t('share.feedNoWindow', { filters: parts.join(', '), url });
  }
  return t(parts.length ? 'share.feed' : 'share.feedAll', {
    filters: parts.join(', '),
    from: from ? formatTime(from, now) : '',
    // Dated against the start: "from Dec 19, 00:40 to 00:40" would read as an empty window.
    to: formatTime(to, from ? new Date(from) : now),
    url,
  });
}

// copy puts text on the clipboard; false when there is none (a page served
// over plain http) or it refuses, and the caller shows the text instead.
export function copy(text: string): Promise<boolean> {
  return (
    navigator.clipboard?.writeText(text).then(
      () => true,
      () => false,
    ) ?? Promise.resolve(false)
  );
}
