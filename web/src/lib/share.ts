// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import type { Alert } from '../api/types';
import { appName, endKnown } from './feed';
import { feedUrl, ranges, type FeedFilters } from './feedUrl';
import { formatDuration, formatStamp, formatTime } from './format';
import { hintParts } from './hint';
import { plain } from './marks';

// endText words the end of the resolved alert a: how long it lasted and until
// when, or when it was last seen for one whose end is not known. format words
// that time.
export function endText(a: Alert, t: TFunction, format: (iso: string) => string = formatTime): string {
  const end = a.ends_at ?? a.last_seen_at;
  if (!endKnown(a)) {
    return t('feed.lastSeen', { time: format(end) });
  }
  const duration = formatDuration(Date.parse(end) - Date.parse(a.starts_at));
  return t('feed.lasted', { duration, time: format(end) });
}

// line is text as one line of at most max characters.
function line(text: string, max: number): string {
  const chars = [...text.replace(/\s+/g, ' ').trim()];
  return chars.length > max ? `${chars.slice(0, max).join('')}...` : chars.join('');
}

// shareAlertText is the line to paste into a chat about a: how bad it is, what
// fires where, since when (a duration would be wrong once read later) and why,
// as far as the snapshot knows, and url, last so that no point sticks to it.
export function shareAlertText(a: Alert, url: string, t: TFunction): string {
  const what = appName(a.app, a.labels.namespace) || a.node || a.labels.namespace;
  const where = what ? `${what} (${a.cluster})` : a.cluster;
  const title = line(plain(a.annotations.summary || a.alertname).replace(/[.\s]+$/, ''), 200);
  const firing = a.status === 'firing';
  const state = firing
    ? t('share.firing', { time: formatStamp(a.starts_at) })
    : t('share.resolved', { end: endText(a, t, formatStamp) });
  const why = firing && !a.hint?.no_target ? hintParts(a.hint, a.starts_at, t).join(', ') : '';
  return `[${a.severity || '?'}] ${where}: ${title}, ${[state, why, url].filter(Boolean).join('. ')}`;
}

// startedText words the start window of f ("started 14:28 - 14:58"), its
// first time by format and the end dated against the start; undefined without
// one.
export function startedText(
  f: FeedFilters,
  t: TFunction,
  format: (iso: string) => string = formatTime,
): string | undefined {
  const { started_from: from, started_to: to } = f;
  if (from && to) {
    return t('feed.started', { from: format(from), to: formatTime(to, new Date(from)) });
  }
  if (from) {
    return t('feed.startedSince', { from: format(from) });
  }
  return to ? t('feed.startedBefore', { to: format(to) }) : undefined;
}

// windowText words the window from f.from to f.to, with one side set as
// "since 14:00" or "until 14:30"; undefined without one.
export function windowText({ from, to }: FeedFilters, t: TFunction): string | undefined {
  if (from && to) {
    return t('feed.window', { from: formatTime(from), to: formatTime(to) });
  }
  if (from) {
    return t('dashboard.since', { time: formatTime(from) });
  }
  return to ? t('silences.until', { time: formatTime(to) }) : undefined;
}

// FilterPart is one filter of the feed: its name ('' when the value says it
// all) and value as a chip and the share text show it, the patch that removes it, and whether the filter bar
// has a control for it (a select, an input, checkboxes).
export type FilterPart = { name: string; value: string; remove: FeedFilters; control: boolean };

// filterParts are the filters of f in the order of its URL. The app names
// its namespace and goes with it.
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
  add('', f.silence && t('feed.oneSilence'), { silence: undefined });
  add('status', f.status, { status: undefined }, true);
  add('severity', f.severity?.join('|'), { severity: undefined }, true);
  add('q', f.q, { q: undefined }, true);
  labels.filter(([k]) => !(f.app && k === 'namespace')).forEach(([k, v]) => add(k, v, without(k)));
  add('started', startedText(f, t), { started_from: undefined, started_to: undefined }, true);
  add('window', windowText(f, t), { from: undefined, to: undefined }, true);
  add('range', f.range && formatDuration(ranges[f.range]), { range: undefined }, true);
  return parts;
}

// partText words p as "name=value"; a window and a silence name themselves.
export function partText(p: FilterPart): string {
  return ['', 'started', 'window'].includes(p.name) ? p.value : `${p.name}=${p.value}`;
}

// fixed is f as it stands at now, so a link shows what the sender saw: a
// range becomes the start window it covers, any other feed ends at now. A
// start window alone stands for itself.
function fixed(f: FeedFilters, now: Date): FeedFilters {
  const to = now.toISOString();
  if (f.range) {
    const started_from = new Date(now.getTime() - ranges[f.range]).toISOString();
    return { ...f, range: undefined, started_from, started_to: to };
  }
  return !f.from && !f.to && (f.started_from || f.started_to) ? f : { ...f, to: f.to || to };
}

// shareFeedUrl is the link on origin to the feed showing f, over its window
// at now.
export function shareFeedUrl(f: FeedFilters, origin: string, now: Date): string {
  return origin + feedUrl(fixed(f, now));
}

// shareFeedText is the line to paste into a chat about the feed showing f:
// its filters, whether it shows the silenced and the inhibited alerts, and
// shareFeedUrl.
export function shareFeedText(f: FeedFilters, origin: string, now: Date, t: TFunction): string {
  const seen = fixed(f, now);
  const { from, to } = seen;
  // The window follows the filters.
  const parts = filterParts(seen, t)
    .filter((p) => p.name !== 'window')
    .map((p) => (p.name === 'started' ? (startedText(seen, t, formatStamp) ?? '') : partText(p)));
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
  if (!from) {
    return t(parts.length ? 'share.feedUntil' : 'share.feedAllUntil', {
      filters: parts.join(', '),
      to: formatStamp(to),
      url,
    });
  }
  return t(parts.length ? 'share.feed' : 'share.feedAll', {
    filters: parts.join(', '),
    from: formatStamp(from),
    // Dated against the start: "from Dec 19, 00:40 to 00:40" would read as an empty window.
    to: formatTime(to, new Date(from)),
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
