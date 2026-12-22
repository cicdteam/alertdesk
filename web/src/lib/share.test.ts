// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n from 'i18next';
import { beforeEach, expect, test, vi } from 'vitest';
import { initI18n } from '../i18n';
import { makeAlert } from '../test/alert';
import { parseFeed } from './feedUrl';
import { copy, filterParts, shareAlertText, shareFeedText, shareFeedUrl, startedText } from './share';

const now = new Date('2026-12-18T15:00:00Z');
const t = () => i18n.getFixedT('en');

beforeEach(async () => {
  await initI18n('en');
});

test('shareAlertText of a firing alert says how bad it is, since when it fires and why', () => {
  const a = makeAlert({ id: 123, cluster: 'prod-1', app: 'checkout-api',
    starts_at: '2026-12-18T14:48:00Z',
    hint: { restarts: 3, reasons: { OOMKilled: 1 }, exit_code: 137, limit: '32Mi' },
  });
  expect(shareAlertText(a, 'https://alertdesk.example.com/a/123', now, t())).toBe(
    '[warning] KubePodCrashLooping prod-1/checkout-api, firing since 14:48, OOMKilled x3, exit 137, limit 32Mi: https://alertdesk.example.com/a/123',
  );
});

test('shareAlertText of a resolved alert says how long it lasted', () => {
  const a = makeAlert({
    id: 7,
    alertname: 'NodeNetworkDown',
    app: '',
    node: 'worker-1',
    status: 'resolved',
    starts_at: '2026-12-18T13:00:00Z',
    ends_at: '2026-12-18T13:06:00Z',
  });
  expect(shareAlertText(a, 'https://alertdesk.example.com/a/7', now, t())).toBe(
    '[warning] NodeNetworkDown prod-1/worker-1, resolved, lasted 6m: https://alertdesk.example.com/a/7',
  );
});

// The same app name in another namespace is another app.
test('shareAlertText names the app in its namespace', () => {
  const a = makeAlert({ id: 1, app: 'checkout', labels: { namespace: 'shop' }, starts_at: '2026-12-18T14:00:00Z' });
  expect(shareAlertText(a, 'u', now, t())).toBe('[warning] KubePodCrashLooping prod-1/shop/checkout, firing since 14:00: u');
});

test('shareAlertText falls back to the namespace, then to the cluster alone', () => {
  const a = makeAlert({ id: 1, app: '', labels: { namespace: 'shop' }, starts_at: '2026-12-18T14:00:00Z' });
  expect(shareAlertText(a, 'u', now, t())).toBe('[warning] KubePodCrashLooping prod-1/shop, firing since 14:00: u');
  expect(shareAlertText({ ...a, labels: {} }, 'u', now, t())).toBe('[warning] KubePodCrashLooping prod-1, firing since 14:00: u');
});

test('shareFeedText turns the relative range into the window as seen', () => {
  const text = shareFeedText({ cluster: 'prod-1', range: '24h' }, 'https://alertdesk.example.com', now, t());
  expect(text).toContain('from=');
  expect(text).toContain('to=');
  expect(text).not.toContain('range=');
  expect(text).toBe(
    'Alerts cluster=prod-1 from Dec 17, 15:00 to Dec 18, 15:00: ' +
      'https://alertdesk.example.com/alerts?cluster=prod-1' +
      '&from=2026-12-17T15%3A00%3A00.000Z&to=2026-12-18T15%3A00%3A00.000Z',
  );
});

test('shareFeedText keeps a fixed window and describes every filter', () => {
  const text = shareFeedText(
    {
      app: 'api',
      status: 'firing',
      severity: ['critical', '?'],
      q: 'oom',
      labels: { pod: 'api-1' },
      from: '2026-12-18T14:00:00Z',
      to: '2026-12-18T14:30:00Z',
      group: 'alert',
    },
    'https://alertdesk.example.com',
    now,
    t(),
  );
  expect(text).toBe(
    'Alerts app=api, status=firing, severity=critical|?, q=oom, pod=api-1 from 14:00 to 14:30: ' +
      'https://alertdesk.example.com/alerts?app=api&status=firing&severity=critical&severity=%3F&q=oom' +
      '&label.pod=api-1&from=2026-12-18T14%3A00%3A00Z&to=2026-12-18T14%3A30%3A00Z&group=alert',
  );
});

test('shareFeedText without filters', () => {
  expect(shareFeedText({ range: '1h' }, 'https://alertdesk.example.com', now, t())).toBe(
    'Alerts from 14:00 to 15:00: https://alertdesk.example.com/alerts' +
      '?from=2026-12-18T14%3A00%3A00.000Z&to=2026-12-18T15%3A00%3A00.000Z',
  );
});

test('shareFeedText says when the silenced alerts are shown too', async () => {
  const f = { cluster: 'prod-1', silenced: true };
  const origin = 'https://alertdesk.example.com';
  expect(shareFeedText(f, origin, now, t())).toMatch(/^Alerts cluster=prod-1, including silenced from /);
  expect(shareFeedText({ silenced: true }, origin, now, t())).toMatch(/^Alerts including silenced from /);
  await initI18n('ru');
  expect(shareFeedText(f, origin, now, i18n.getFixedT('ru'))).toMatch(/^Алерты cluster=prod-1, включая заглушённые с /);
});

test('shareFeedText says when the inhibited alerts are shown too', async () => {
  const origin = 'https://alertdesk.example.com';
  expect(shareFeedText({ inhibited: true }, origin, now, t())).toMatch(/^Alerts including inhibited from /);
  const both = { cluster: 'prod-1', silenced: true, inhibited: true };
  expect(shareFeedText(both, origin, now, t())).toMatch(
    /^Alerts cluster=prod-1, including silenced, including inhibited from /,
  );
  await initI18n('ru');
  expect(shareFeedText({ inhibited: true }, origin, now, i18n.getFixedT('ru'))).toMatch(/^Алерты включая подавленные с /);
});

test('shareFeedUrl is the link in shareFeedText', () => {
  const origin = 'https://alertdesk.example.com';
  expect(shareFeedUrl({ cluster: 'prod-1', silenced: true }, origin, now)).toBe(
    'https://alertdesk.example.com/alerts?cluster=prod-1' +
      '&from=2026-12-17T15%3A00%3A00.000Z&to=2026-12-18T15%3A00%3A00.000Z&silenced=include',
  );
  for (const f of [
    { cluster: 'prod-1', range: '6h', group: 'none', silenced: true },
    { app: 'api', from: '2026-12-18T14:00:00Z', to: '2026-12-18T14:30:00Z' },
    { to: '2026-12-18T14:30:00Z' },
    { started_from: '2026-12-18T14:28:00Z' },
    { range: '6h', started_to: '2026-12-18T14:58:00Z' },
    {},
  ] as const) {
    expect(shareFeedText(f, origin, now, t())).toMatch(/: (\S+)$/);
    expect(shareFeedText(f, origin, now, t()).split(': ').at(-1)).toBe(shareFeedUrl(f, origin, now));
  }
});

// "from Dec 19, 00:40 to 00:40" read like an empty window.
test('shareFeedText dates the end of the window when its day is not the day of the start', () => {
  const at = new Date('2026-12-20T00:40:00Z');
  expect(shareFeedText({ cluster: 'dev' }, 'https://alertdesk.example.com', at, t())).toBe(
    'Alerts cluster=dev from Dec 19, 00:40 to Dec 20, 00:40: ' +
      'https://alertdesk.example.com/alerts?cluster=dev' +
      '&from=2026-12-19T00%3A40%3A00.000Z&to=2026-12-20T00%3A40%3A00.000Z',
  );
});

const startedFrom = '2026-12-18T14:28:00.123456Z';
const startedTo = '2026-12-18T14:58:00.123456Z';

test('shareFeedText names the fingerprint filter', () => {
  expect(shareFeedText({ fingerprint: '0123456789abcdef' }, 'https://alertdesk.example.com', now, t())).toMatch(
    /^Alerts fingerprint=0123456789abcdef from /,
  );
});

test('startedText words the start window', () => {
  vi.useFakeTimers({ now, toFake: ['Date'] });
  expect(startedText({ started_from: startedFrom, started_to: startedTo }, t())).toBe('started 14:28 - 14:58');
  expect(startedText({ started_from: startedFrom }, t())).toBe('started since 14:28');
  expect(startedText({ started_to: startedTo }, t())).toBe('started before 14:58');
  expect(startedText({ from: startedFrom }, t())).toBeUndefined();
  expect(startedText({ started_from: '2026-12-17T23:00:00Z', started_to: '2026-12-18T01:00:00Z' }, t())).toBe(
    'started Dec 17, 23:00 - Dec 18, 01:00',
  );
});

test('shareFeedUrl and shareFeedText keep a start window without a period as it is', () => {
  vi.useFakeTimers({ now, toFake: ['Date'] });
  const origin = 'https://alertdesk.example.com';
  const f = { cluster: 'dev', started_from: startedFrom, started_to: startedTo };
  const url =
    'https://alertdesk.example.com/alerts?cluster=dev' +
    '&started_from=2026-12-18T14%3A28%3A00.123456Z&started_to=2026-12-18T14%3A58%3A00.123456Z';
  expect(shareFeedUrl(f, origin, now)).toBe(url);
  expect(shareFeedText(f, origin, now, t())).toBe(`Alerts cluster=dev, started 14:28 - 14:58: ${url}`);
});

// A link may carry a range beside a start window (an old link, an edit by
// hand): the shared link keeps both.
test('shareFeedUrl fixes the range and keeps the start window beside it', () => {
  vi.useFakeTimers({ now, toFake: ['Date'] });
  const origin = 'https://alertdesk.example.com';
  expect(shareFeedUrl({ range: '7d', started_from: startedFrom }, origin, now)).toBe(
    'https://alertdesk.example.com/alerts' +
      '?from=2026-12-11T15%3A00%3A00.000Z&to=2026-12-18T15%3A00%3A00.000Z' +
      '&started_from=2026-12-18T14%3A28%3A00.123456Z',
  );
  expect(shareFeedText({ range: '7d', started_from: startedFrom }, origin, now, t())).toMatch(
    /^Alerts started since 14:28 from Dec 11, 15:00 to Dec 18, 15:00: /,
  );
});

// The same app name in another namespace is another app: the namespace goes
// with the app, in its name and in its removal.
test('filterParts names each filter, the app in its namespace, and marks those with a control', () => {
  const f = parseFeed(
    new URLSearchParams(
      'source=dev&app=checkout&label.namespace=shop&alertname=X&label.team=a&cluster=dev' +
        '&severity=critical&severity=warning',
    ),
  );
  const parts = filterParts(f, t());
  expect(parts.map((p) => [p.name, p.value, p.control])).toEqual([
    ['source', 'dev', false],
    ['cluster', 'dev', true],
    ['app', 'shop/checkout', false],
    ['alertname', 'X', false],
    ['severity', 'critical|warning', true],
    ['team', 'a', false],
  ]);
  expect(parts[2]?.remove).toEqual({ app: undefined, labels: { team: 'a' } });
  expect(parts[5]?.remove).toEqual({ labels: { namespace: 'shop' } });
  const text = shareFeedText(f, 'https://alertdesk.example.com', now, t());
  expect(text).toMatch(
    /^Alerts source=dev, cluster=dev, app=shop\/checkout, alertname=X, severity=critical\|warning, team=a from /,
  );
  expect(text.split(' from ')[0]).not.toContain('namespace');
});

test('filterParts names the node, the status, the search, the start window and the period', () => {
  vi.useFakeTimers({ now, toFake: ['Date'] });
  const f = {
    node: 'worker-1',
    fingerprint: '0123456789abcdef',
    status: 'firing',
    q: 'oom',
    labels: { namespace: 'shop' },
    started_from: startedFrom,
    range: '6h',
  } as const;
  const parts = filterParts(f, t());
  expect(parts.map((p) => [p.name, p.value, p.control])).toEqual([
    ['node', 'worker-1', true],
    ['fingerprint', '0123456789abcdef', false],
    ['status', 'firing', true],
    ['q', 'oom', true],
    ['namespace', 'shop', false],
    ['started', 'started since 14:28', true],
    ['range', '6h', true],
  ]);
  expect(parts.at(-2)?.remove).toEqual({ started_from: undefined, started_to: undefined });
  expect(parts.at(-1)?.remove).toEqual({ range: undefined, from: undefined, to: undefined });
  // The default period is no filter; a window is the period as the select words it.
  expect(filterParts({ range: '24h' }, t())).toEqual([]);
  expect(
    filterParts({ range: '6h', from: '2026-12-18T14:00:00Z', to: '2026-12-18T14:30:00Z' }, t()).map((p) => [
      p.name,
      p.value,
    ]),
  ).toEqual([['range', '14:00 - 14:30']]);
});

test('copy writes to the clipboard', async () => {
  const writeText = vi.fn(() => Promise.resolve());
  vi.stubGlobal('navigator', { clipboard: { writeText } });
  expect(await copy('text')).toBe(true);
  expect(writeText).toHaveBeenCalledWith('text');
});

test('copy is false when the clipboard is missing or refuses', async () => {
  vi.stubGlobal('navigator', {});
  expect(await copy('text')).toBe(false);
  vi.stubGlobal('navigator', { clipboard: { writeText: () => Promise.reject(new DOMException('denied')) } });
  expect(await copy('text')).toBe(false);
});
