// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n from 'i18next';
import { beforeEach, expect, test, vi } from 'vitest';
import { initI18n } from '../i18n';
import { makeAlert } from '../test/alert';
import { parseFeed } from './feedUrl';
import { copy, filterParts, partText, shareAlertText, shareFeedText, shareFeedUrl, startedText } from './share';

const now = new Date('2026-12-18T15:00:00Z');
const t = () => i18n.getFixedT('en');

beforeEach(async () => {
  await initI18n('en');
});

const url = 'https://alertdesk.example.com/a/123';

// Read in a chat, maybe the next day and in another time zone.
test('shareAlertText of a firing alert says how bad it is, what fires where, since when and why', () => {
  const a = makeAlert({
    id: 1,
    app: 'checkout',
    labels: { namespace: 'shop' },
    annotations: { summary: 'Pod is crash looping.\n' },
    starts_at: '2026-12-18T14:48:00Z',
    hint: { restarts: 3, reasons: { OOMKilled: 1 }, exit_code: 137, limit: '32Mi' },
  });
  expect(shareAlertText(a, url, t())).toBe(
    '[warning] shop/checkout (prod-1): Pod is crash looping, firing since Dec 18, 14:48 UTC. ' +
      `OOMKilled x3, exit 137, limit 32Mi. ${url}`,
  );
});

test('shareAlertText of a resolved alert says how long it lasted, or when it was last seen', async () => {
  const a = makeAlert({
    id: 1,
    alertname: 'NodeNetworkDown',
    app: '',
    node: 'worker-1',
    status: 'resolved',
    resolved_by: 'am',
    starts_at: '2026-12-18T13:00:00Z',
    ends_at: '2026-12-18T13:06:00Z',
    // Why it fired is no news once it does not.
    hint: { node_conditions: ['NetworkUnavailable'] },
  });
  expect(shareAlertText(a, url, t())).toBe(
    `[warning] worker-1 (prod-1): NodeNetworkDown, resolved, lasted 6m, until Dec 18, 13:06 UTC. ${url}`,
  );
  expect(shareAlertText({ ...a, resolved_by: 'source_removed' }, url, t())).toBe(
    `[warning] worker-1 (prod-1): NodeNetworkDown, resolved, last seen Dec 18, 13:06 UTC. ${url}`,
  );
  await initI18n('ru');
  expect(shareAlertText(a, url, i18n.getFixedT('ru'))).toBe(
    `[warning] worker-1 (prod-1): NodeNetworkDown, resolved, длился 6\u00a0мин, до 18 дек., 13:06 UTC. ${url}`,
  );
});

test('shareAlertText falls back to the namespace, then to the cluster alone', () => {
  const a = makeAlert({ id: 1, app: '', severity: '', labels: { namespace: 'shop' }, starts_at: '2026-12-18T14:00:00Z' });
  const since = 'KubePodCrashLooping, firing since Dec 18, 14:00 UTC';
  expect(shareAlertText(a, 'u', t())).toBe(`[?] shop (prod-1): ${since}. u`);
  expect(shareAlertText({ ...a, labels: {} }, 'u', t())).toBe(`[?] prod-1: ${since}. u`);
});

// One line of a chat, whatever the rule says; "no target" explains nothing.
test('shareAlertText keeps to one short line without marks, and gives no reason it does not know', () => {
  const summary = `Pod **api-1**\nis \`down\`: ${'x'.repeat(500)}`;
  const a = makeAlert({ id: 1, app: 'api', annotations: { summary }, hint: { no_target: 'no target in labels' } });
  const text = shareAlertText(a, 'u', t());
  expect(text).toMatch(/^\[warning\] api \(prod-1\): Pod api-1 is down: x+\.\.\., firing since [^.]+\. u$/);
  expect(text.length).toBeLessThan(300);
});

test('shareFeedText turns the range into the start window as seen', () => {
  const text = shareFeedText({ cluster: 'prod-1', range: '24h' }, 'https://alertdesk.example.com', now, t());
  expect(text).toBe(
    'Alerts cluster=prod-1, started Dec 17, 15:00 UTC - Dec 18, 15:00: ' +
      'https://alertdesk.example.com/alerts?cluster=prod-1' +
      '&started_from=2026-12-17T15%3A00%3A00.000Z&started_to=2026-12-18T15%3A00%3A00.000Z',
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
    'Alerts app=api, status=firing, severity=critical|?, q=oom, pod=api-1 from Dec 18, 14:00 UTC to 14:30: ' +
      'https://alertdesk.example.com/alerts?app=api&status=firing&severity=critical&severity=%3F&q=oom' +
      '&label.pod=api-1&from=2026-12-18T14%3A00%3A00Z&to=2026-12-18T14%3A30%3A00Z&group=alert',
  );
});

test('shareFeedText without filters', async () => {
  const origin = 'https://alertdesk.example.com';
  expect(shareFeedText({ range: '1h' }, origin, now, t())).toBe(
    'Alerts started Dec 18, 14:00 UTC - 15:00: https://alertdesk.example.com/alerts' +
      '?started_from=2026-12-18T14%3A00%3A00.000Z&started_to=2026-12-18T15%3A00%3A00.000Z',
  );
  expect(shareFeedText({ from: '2026-12-18T14:00:00Z' }, origin, now, t())).toBe(
    'Alerts from Dec 18, 14:00 UTC to 15:00: https://alertdesk.example.com/alerts' +
      '?from=2026-12-18T14%3A00%3A00Z&to=2026-12-18T15%3A00%3A00.000Z',
  );
  const url = 'https://alertdesk.example.com/alerts?to=2026-12-18T15%3A00%3A00.000Z';
  expect(shareFeedText({}, origin, now, t())).toBe(`Alerts until Dec 18, 15:00 UTC: ${url}`);
  await initI18n('ru');
  expect(shareFeedText({}, origin, now, i18n.getFixedT('ru'))).toBe(`Алерты по 18 дек., 15:00 UTC: ${url}`);
});

test('shareFeedText says when the silenced alerts are shown too', async () => {
  const f = { cluster: 'prod-1', silenced: true };
  const origin = 'https://alertdesk.example.com';
  expect(shareFeedText(f, origin, now, t())).toMatch(/^Alerts cluster=prod-1, including silenced until /);
  expect(shareFeedText({ silenced: true }, origin, now, t())).toMatch(/^Alerts including silenced until /);
  await initI18n('ru');
  expect(shareFeedText(f, origin, now, i18n.getFixedT('ru'))).toMatch(/^Алерты cluster=prod-1, включая заглушённые по /);
});

test('shareFeedText says when the inhibited alerts are shown too', async () => {
  const origin = 'https://alertdesk.example.com';
  expect(shareFeedText({ inhibited: true }, origin, now, t())).toMatch(/^Alerts including inhibited until /);
  const both = { cluster: 'prod-1', silenced: true, inhibited: true };
  expect(shareFeedText(both, origin, now, t())).toMatch(
    /^Alerts cluster=prod-1, including silenced, including inhibited until /,
  );
  await initI18n('ru');
  expect(shareFeedText({ inhibited: true }, origin, now, i18n.getFixedT('ru'))).toMatch(/^Алерты включая подавленные по /);
});

test('shareFeedUrl is the link in shareFeedText', () => {
  const origin = 'https://alertdesk.example.com';
  expect(shareFeedUrl({ cluster: 'prod-1', silenced: true }, origin, now)).toBe(
    'https://alertdesk.example.com/alerts?cluster=prod-1' +
      '&to=2026-12-18T15%3A00%3A00.000Z&silenced=include',
  );
  for (const f of [
    { cluster: 'prod-1', range: '6h', group: 'none', silenced: true },
    { app: 'api', from: '2026-12-18T14:00:00Z', to: '2026-12-18T14:30:00Z' },
    { to: '2026-12-18T14:30:00Z' },
    { started_from: '2026-12-18T14:28:00Z' },
    {},
  ] as const) {
    expect(shareFeedText(f, origin, now, t())).toMatch(/: (\S+)$/);
    expect(shareFeedText(f, origin, now, t()).split(': ').at(-1)).toBe(shareFeedUrl(f, origin, now));
  }
});

// "from Dec 19, 00:40 to 00:40" read like an empty window.
test('shareFeedText dates the end of the window when its day is not the day of the start', () => {
  const at = new Date('2026-12-20T00:40:00Z');
  const f = { cluster: 'dev', from: '2026-12-19T00:40:00Z' };
  expect(shareFeedText(f, 'https://alertdesk.example.com', at, t())).toBe(
    'Alerts cluster=dev from Dec 19, 00:40 UTC to Dec 20, 00:40: ' +
      'https://alertdesk.example.com/alerts?cluster=dev' +
      '&from=2026-12-19T00%3A40%3A00Z&to=2026-12-20T00%3A40%3A00.000Z',
  );
});

const startedFrom = '2026-12-18T14:28:00.123456Z';
const startedTo = '2026-12-18T14:58:00.123456Z';

test('shareFeedText names the fingerprint filter', () => {
  expect(shareFeedText({ fingerprint: '0123456789abcdef' }, 'https://alertdesk.example.com', now, t())).toMatch(
    /^Alerts fingerprint=0123456789abcdef until /,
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

test('shareFeedUrl and shareFeedText keep a start window as it is', () => {
  vi.useFakeTimers({ now, toFake: ['Date'] });
  const origin = 'https://alertdesk.example.com';
  const f = { cluster: 'dev', started_from: startedFrom, started_to: startedTo };
  const url =
    'https://alertdesk.example.com/alerts?cluster=dev' +
    '&started_from=2026-12-18T14%3A28%3A00.123456Z&started_to=2026-12-18T14%3A58%3A00.123456Z';
  expect(shareFeedUrl(f, origin, now)).toBe(url);
  expect(shareFeedText(f, origin, now, t())).toBe(`Alerts cluster=dev, started Dec 18, 14:28 UTC - 14:58: ${url}`);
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
    /^Alerts source=dev, cluster=dev, app=shop\/checkout, alertname=X, severity=critical\|warning, team=a until /,
  );
  expect(text.split(' until ')[0]).not.toContain('namespace');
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
    from: '2026-12-18T14:00:00Z',
  } as const;
  const parts = filterParts(f, t());
  expect(parts.map((p) => [p.name, p.value, p.control])).toEqual([
    ['node', 'worker-1', true],
    ['fingerprint', '0123456789abcdef', false],
    ['status', 'firing', true],
    ['q', 'oom', true],
    ['namespace', 'shop', false],
    ['started', 'started since 14:28', true],
    ['window', 'since 14:00', true],
  ]);
  expect(parts.at(-2)?.remove).toEqual({ started_from: undefined, started_to: undefined });
  expect(parts.at(-1)?.remove).toEqual({ from: undefined, to: undefined });
  expect(filterParts({ range: '24h' }, t()).map((p) => [p.name, p.value])).toEqual([['range', '1d']]);
});

test('filterParts words a window, one-sided too, and its chip needs no name', async () => {
  vi.useFakeTimers({ now, toFake: ['Date'] });
  const [from, to] = ['2026-12-17T14:00:00Z', '2026-12-18T14:30:00Z'];
  const chips = () => [{ from, to }, { from }, { to }].map((f) => filterParts(f, i18n.t).map(partText));
  expect(chips()).toEqual([['Dec 17, 14:00 - 14:30'], ['since Dec 17, 14:00'], ['until 14:30']]);
  await initI18n('ru');
  expect(chips()).toEqual([['17 дек., 14:00 - 14:30'], ['с 17 дек., 14:00'], ['до 14:30']]);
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
