// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { expect, test } from 'vitest';
import { apiQuery, feedUrl, parseFeed, type FeedFilters } from './feedUrl';

test('feedUrl writes the filters set', () => {
  expect(feedUrl({ cluster: 'prod-1', status: 'firing' })).toBe('/alerts?cluster=prod-1&status=firing');
});

test('feedUrl leaves out the defaults', () => {
  expect(
    feedUrl({ severity: ['critical', '?'], labels: { namespace: 'shop' }, range: '24h', group: 'app' }),
  ).toBe('/alerts?severity=critical&severity=%3F&label.namespace=shop');
});

test('feedUrl writes silenced=include', () => {
  expect(feedUrl({ silenced: true })).toBe('/alerts?silenced=include');
});

test('feedUrl writes the keys in a fixed order', () => {
  expect(
    feedUrl({
      silenced: true,
      inhibited: true,
      group: 'none',
      to: '2026-12-18T15:00:00Z',
      from: '2026-12-18T01:05:00Z',
      range: '6h',
      labels: { pod: 'api-1' },
      q: 'oom kill',
      severity: ['warning'],
      status: 'resolved',
      node: 'worker-1',
      alertname: 'KubePodCrashLooping',
      app: 'api',
      cluster: 'prod-1',
      source: 'am-1',
    }),
  ).toBe(
    '/alerts?source=am-1&cluster=prod-1&app=api&alertname=KubePodCrashLooping&node=worker-1&status=resolved' +
      '&severity=warning&q=oom+kill&label.pod=api-1&range=6h' +
      '&from=2026-12-18T01%3A05%3A00Z&to=2026-12-18T15%3A00%3A00Z&group=none&inhibited=include&silenced=include',
  );
});

test('feedUrl leaves out empty values', () => {
  expect(feedUrl({ cluster: '', severity: [], q: '', labels: {}, inhibited: false, silenced: false })).toBe('/alerts');
});

test('parseFeed reads back what feedUrl writes', () => {
  const f: FeedFilters = {
    source: 'am-1',
    cluster: 'prod-1',
    app: 'api',
    alertname: 'KubePodCrashLooping',
    node: 'worker-1',
    status: 'resolved',
    severity: ['critical', '?'],
    q: 'oom kill',
    labels: { pod: 'api-1', namespace: 'shop' },
    range: '6h',
    from: '2026-12-18T01:05:00Z',
    to: '2026-12-18T15:00:00Z',
    group: 'none',
    inhibited: true,
    silenced: true,
  };
  const url = feedUrl(f);
  expect(parseFeed(new URLSearchParams(url.slice(url.indexOf('?') + 1)))).toStrictEqual(f);
});

test('parseFeed leaves out defaults, unknown keys and bad values', () => {
  expect(parseFeed(new URLSearchParams(''))).toStrictEqual({});
  expect(
    parseFeed(new URLSearchParams('status=open&range=2h&group=all&inhibited=yes&silenced=yes&cluster=&label.=x&foo=1&from=x')),
  ).toStrictEqual({});
});

test('parseFeed opens old links of the renamed groupings', () => {
  expect(parseFeed(new URLSearchParams('group=rule_app'))).toStrictEqual({ group: 'app' });
  expect(parseFeed(new URLSearchParams('group=rule'))).toStrictEqual({ group: 'alert' });
  expect(parseFeed(new URLSearchParams('group=alert'))).toStrictEqual({ group: 'alert' });
  expect(feedUrl(parseFeed(new URLSearchParams('cluster=prod-1&group=rule_app')))).toBe('/alerts?cluster=prod-1');
});

const now = new Date('2026-12-18T15:00:00Z');

test('apiQuery turns range into from and does not send group', () => {
  const q = apiQuery({ cluster: 'prod-1', range: '6h', group: 'alert' }, now);
  expect(q.toString()).toBe('cluster=prod-1&from=2026-12-18T09%3A00%3A00.000Z');
});

test('apiQuery sends silenced', () => {
  expect(apiQuery({ silenced: true, group: 'none' }, now).toString()).toBe('silenced=include');
});

test('apiQuery sends labels as label.<name>', () => {
  expect(apiQuery({ labels: { pod: 'api-1' } }, now).get('label.pod')).toBe('api-1');
});

test('apiQuery uses the API names and passes from and to as they are', () => {
  expect(
    apiQuery(
      {
        source: 'am-1',
        cluster: 'prod-1',
        app: 'api',
        alertname: 'KubePodCrashLooping',
        node: 'worker-1',
        status: 'resolved',
        severity: ['critical', '?'],
        q: 'oom kill',
        labels: { pod: 'api-1' },
        range: '6h',
        from: '2026-12-18T01:05:00Z',
        to: '2026-12-18T15:00:00Z',
        group: 'none',
        inhibited: true,
        silenced: true,
      },
      now,
    ).toString(),
  ).toBe(
    'source=am-1&cluster=prod-1&app=api&alertname=KubePodCrashLooping&node=worker-1&status=resolved' +
      '&severity=critical&severity=%3F&q=oom+kill&label.pod=api-1' +
      '&from=2026-12-18T01%3A05%3A00Z&to=2026-12-18T15%3A00%3A00Z&inhibited=include&silenced=include',
  );
});

test('apiQuery leaves the default 24 h to the API', () => {
  expect(apiQuery({}, now).toString()).toBe('');
});

test('parseFeed takes from and to only as RFC 3339 times', () => {
  expect(
    parseFeed(new URLSearchParams('from=2026-12-18T01:05:00.000Z&to=2026-12-18T18:00:00%2B03:00')),
  ).toStrictEqual({ from: '2026-12-18T01:05:00.000Z', to: '2026-12-18T18:00:00+03:00' });
  for (const bad of [
    '2026-12-18',
    'Dec 18 2026 15:00',
    '1766000000',
    '2026-13-18T01:05:00Z',
    '2026-12-18T01:05:00',
    // Date.parse rolls these over to the next day; the API refuses them.
    '2026-02-30T00:00:00Z',
    '2026-12-18T24:00:00Z',
    '2026-12-31T23:59:60+03:00',
  ]) {
    expect(parseFeed(new URLSearchParams({ from: bad }))).toStrictEqual({});
  }
});

test('parseFeed drops a window that ends before it starts', () => {
  expect(
    parseFeed(new URLSearchParams('cluster=prod-1&from=2026-12-18T15:00:00Z&to=2026-12-18T14:00:00Z')),
  ).toStrictEqual({ cluster: 'prod-1' });
});

const startedWindow: FeedFilters = {
  cluster: 'dev',
  fingerprint: '0123456789abcdef',
  silence: ['0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40', '7e2b9a10-1111-4222-8333-444455556666'],
  started_from: '2026-12-18T14:28:00.123456Z',
  started_to: '2026-12-18T14:58:00.123456Z',
  silenced: true,
};

test('feedUrl writes the fingerprint, the silences and the start window, and parseFeed reads them back', () => {
  const url = feedUrl(startedWindow);
  expect(url).toBe(
    '/alerts?cluster=dev&fingerprint=0123456789abcdef' +
      '&silence=0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40&silence=7e2b9a10-1111-4222-8333-444455556666' +
      '&started_from=2026-12-18T14%3A28%3A00.123456Z&started_to=2026-12-18T14%3A58%3A00.123456Z&silenced=include',
  );
  expect(parseFeed(new URLSearchParams(url.slice(url.indexOf('?') + 1)))).toStrictEqual(startedWindow);
});

test('parseFeed drops a bad fingerprint, a bad silence, a bad start time and a start window that ends before it starts', () => {
  expect(parseFeed(new URLSearchParams('fingerprint=xyz&silence=xyz&started_from=x&started_to=2026-02-30T00:00:00Z'))).toStrictEqual(
    {},
  );
  expect(parseFeed(new URLSearchParams('fingerprint=0123456789ABCDEF'))).toStrictEqual({});
  expect(
    parseFeed(new URLSearchParams('cluster=dev&started_from=2026-12-18T15:00:00Z&started_to=2026-12-18T14:00:00Z')),
  ).toStrictEqual({ cluster: 'dev' });
  expect(parseFeed(new URLSearchParams('started_to=2026-12-18T14:00:00Z'))).toStrictEqual({
    started_to: '2026-12-18T14:00:00Z',
  });
});

// A link may carry a range or from and to beside a start window (an old link,
// an edit by hand): both reach the API.
test('parseFeed and apiQuery keep a range beside a start window', () => {
  const f = parseFeed(
    new URLSearchParams('range=7d&started_from=2026-12-18T14:28:00.123456Z&started_to=2026-12-18T14:58:00.123456Z'),
  );
  expect(f).toStrictEqual({
    range: '7d',
    started_from: '2026-12-18T14:28:00.123456Z',
    started_to: '2026-12-18T14:58:00.123456Z',
  });
  expect(apiQuery(f, now).toString()).toBe(
    'from=2026-12-11T15%3A00%3A00.000Z' +
      '&started_from=2026-12-18T14%3A28%3A00.123456Z&started_to=2026-12-18T14%3A58%3A00.123456Z',
  );
});
