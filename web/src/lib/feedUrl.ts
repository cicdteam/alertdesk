// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

const hourMs = 3_600_000;

// ranges are the feed's relative ranges, as long as they say.
export const ranges = {
  '1h': hourMs,
  '6h': 6 * hourMs,
  '12h': 12 * hourMs,
  '24h': 24 * hourMs,
  '7d': 7 * 24 * hourMs,
  '30d': 30 * 24 * hourMs,
};

export type Range = keyof typeof ranges;

// FeedFilters is what the feed shows, as its URL carries it.
export type FeedFilters = {
  source?: string;
  cluster?: string;
  app?: string;
  alertname?: string;
  node?: string;
  fingerprint?: string; // the firings of one alert
  silence?: string[]; // the firing alerts it mutes: one id, or the two of a deployment
  status?: 'firing' | 'resolved';
  severity?: string[];
  q?: string;
  labels?: Record<string, string>; // label.<name>=<value>
  range?: Range; // default 24h
  from?: string; // RFC 3339; from and to replace range when set
  to?: string;
  started_from?: string; // RFC 3339, as the API gave it: started in [started_from, started_to]
  started_to?: string;
  group?: 'app' | 'alert' | 'none'; // default app
  inhibited?: boolean; // inhibited=include
  silenced?: boolean; // silenced=include
};

// renamedGroups are the groupings of links shared before their rename.
const renamedGroups = new Map([
  ['rule_app', 'app'],
  ['rule', 'alert'],
]);

// query is the query of the feed page showing f: keys in the order of
// FeedFilters, without empty values and defaults.
function query(f: FeedFilters): URLSearchParams {
  const p = new URLSearchParams();
  const add = (k: string, v: string | undefined) => {
    if (v) {
      p.append(k, v);
    }
  };
  add('source', f.source);
  add('cluster', f.cluster);
  add('app', f.app);
  add('alertname', f.alertname);
  add('node', f.node);
  add('fingerprint', f.fingerprint);
  f.silence?.forEach((id) => add('silence', id));
  add('status', f.status);
  f.severity?.forEach((s) => add('severity', s));
  add('q', f.q);
  Object.entries(f.labels ?? {}).forEach(([k, v]) => add(`label.${k}`, v));
  add('range', f.range === '24h' ? undefined : f.range);
  add('from', f.from);
  add('to', f.to);
  add('started_from', f.started_from);
  add('started_to', f.started_to);
  add('group', f.group === 'app' ? undefined : f.group);
  add('inhibited', f.inhibited ? 'include' : undefined);
  add('silenced', f.silenced ? 'include' : undefined);
  return p;
}

// feedUrl is the feed page showing f.
export function feedUrl(f: FeedFilters): string {
  const s = query(f).toString();
  return s ? `/alerts?${s}` : '/alerts';
}

// oneOf is v when it is one of values, else undefined.
function oneOf<T extends string>(v: string | null, values: readonly T[]): T | undefined {
  return values.find((x) => x === v);
}

// rfc3339 is the shape of the times the API takes.
const rfc3339 = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|([+-])(\d\d):(\d\d))$/;

// validTime tells a time the API reads. Date.parse rolls an impossible one
// such as February 30 or 24:00 over to the next day, so the time read must
// still read as written at its own offset.
function validTime(v: string): boolean {
  const m = rfc3339.exec(v);
  const ms = Date.parse(v);
  if (!m || Number.isNaN(ms)) {
    return false;
  }
  const offset = m[2] === 'Z' ? 0 : (m[3] === '-' ? -1 : 1) * (Number(m[4]) * 60 + Number(m[5])) * 60_000;
  return new Date(ms + offset).toISOString().slice(0, 19) === v.slice(0, 19);
}

// parseFeed is the inverse of feedUrl: the filters of the feed's query,
// without empty values; unknown keys and values are left out.
export function parseFeed(search: URLSearchParams): FeedFilters {
  const f: FeedFilters = {};
  for (const k of ['source', 'cluster', 'app', 'alertname', 'node', 'q'] as const) {
    const v = search.get(k);
    if (v) {
      f[k] = v;
    }
  }
  const fingerprint = search.get('fingerprint');
  if (fingerprint && /^[0-9a-f]{16}$/.test(fingerprint)) {
    f.fingerprint = fingerprint;
  }
  const silence = search.getAll('silence').filter((id) => /^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(id));
  if (silence.length) {
    f.silence = silence.slice(0, 2); // the API takes no more
  }
  // A time the API or the page could not read would break the feed, and so
  // would a window that ends before it starts.
  for (const k of ['from', 'to', 'started_from', 'started_to'] as const) {
    const v = search.get(k);
    if (v && validTime(v)) {
      f[k] = v;
    }
  }
  const endsBefore = (from?: string, to?: string) => !!from && !!to && Date.parse(from) > Date.parse(to);
  if (endsBefore(f.from, f.to)) {
    delete f.from;
    delete f.to;
  }
  if (endsBefore(f.started_from, f.started_to)) {
    delete f.started_from;
    delete f.started_to;
  }
  const status = oneOf(search.get('status'), ['firing', 'resolved'] as const);
  if (status) {
    f.status = status;
  }
  const severity = search.getAll('severity').filter(Boolean);
  if (severity.length) {
    f.severity = severity;
  }
  const labels = [...search].filter(([k, v]) => k.length > 'label.'.length && k.startsWith('label.') && v);
  if (labels.length) {
    f.labels = Object.fromEntries(labels.map(([k, v]) => [k.slice('label.'.length), v]));
  }
  const range = oneOf(search.get('range'), Object.keys(ranges) as Range[]);
  if (range) {
    f.range = range;
  }
  const g = search.get('group');
  const group = oneOf(g && (renamedGroups.get(g) ?? g), ['app', 'alert', 'none'] as const);
  if (group) {
    f.group = group;
  }
  if (search.get('inhibited') === 'include') {
    f.inhibited = true;
  }
  if (search.get('silenced') === 'include') {
    f.silenced = true;
  }
  return f;
}

// apiQuery is the query of GET /api/v1/alerts for f at now: the names of
// the feed's URL without range and group; from and to as they are, else
// from = now - range. The default range goes as no time at all: the API
// then takes the 24 hours before each request.
export function apiQuery(f: FeedFilters, now: Date): URLSearchParams {
  const from = f.from || f.to || !f.range ? f.from : new Date(now.getTime() - ranges[f.range]).toISOString();
  return query({ ...f, range: undefined, group: undefined, from });
}
