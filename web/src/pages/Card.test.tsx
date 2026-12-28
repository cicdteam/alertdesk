// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import type {
  Alert,
  Brief,
  ClusterRow,
  Context,
  Dashboard,
  LogView,
  Part,
  PodsView,
  Silence,
  SnapshotResponse,
} from '../api/types';
import { App } from '../App';
import { initI18n } from '../i18n';
import { makeAlert } from '../test/alert';
import { cannotSilence, fetchStub, json, pending, signedIn, type Routes } from '../test/fetchStub';

vi.mock('uplot', () => import('../test/uPlotFake'));

const now = '2026-12-18T15:00:00Z';

const alert = (p: Partial<Alert> = {}) =>
  makeAlert({
    id: 7,
    source: 'am-prod-1',
    severity: 'critical',
    app: 'checkout',
    starts_at: '2026-12-18T14:48:00Z',
    labels: { alertname: 'KubePodCrashLooping', namespace: 'shop', pod: 'checkout-1', team: 'team-checkout' },
    annotations: { summary: 'Pod is crash looping' },
    hint: { pods: 2, restarts: 4, reasons: { OOMKilled: 4 }, rollout_at: '2026-12-11T10:00:00Z' },
    snapshot_id: 3,
    ...p,
  });

const brief = (id: number, start: string, alertname: string, p: Partial<Brief> = {}): Brief => ({
  id,
  alertname,
  title: alertname,
  severity: 'warning',
  status: 'firing',
  state: 'active',
  silenced: false,
  starts_at: `2026-12-18T${start}:00Z`,
  app: 'checkout',
  node: '',
  namespace: 'shop',
  ...p,
});

const context = (p: Partial<Context> = {}): Context => ({
  condition_start: '2026-12-18T14:43:00Z',
  nearby: [brief(3, '14:40', 'TargetDown'), brief(4, '14:50', 'HighErrorRate', { silenced: true })],
  // As the API gives them: microseconds the browser's Date would drop.
  nearby_from: '2026-12-18T14:28:00.123456Z',
  nearby_to: '2026-12-18T14:58:00.123456Z',
  started_here: 3,
  other_clusters: [{ cluster: 'prod-2', count: 5 }],
  earlier: {
    count: 3,
    resolved: 3,
    median_seconds: 360,
    started_to: '2026-12-18T14:47:59.999999Z',
    last: [brief(5, '09:00', 'KubePodCrashLooping', { status: 'resolved', ends_at: '2026-12-18T09:06:00Z' })],
  },
  links: { runbook: 'https://wiki.example.com/runbook', generator: '', grafana: '' },
  ...p,
});

const noEarlier = {
  count: 0,
  resolved: 0,
  median_seconds: 0,
  started_to: '2026-12-18T14:47:59.999999Z',
  last: [],
};

const dashboard = (state: ClusterRow['state'], since?: string): Dashboard => ({
  now,
  clusters: [{ name: 'prod-1', state, since, counts: {}, silenced: 0, inhibited: 0 }],
  apps: [],
  infra: [],
  chronic: [],
  resolved_12h: {},
  noisy_24h: [],
  broken_rules: 0,
  broken_rule_sources: [],
  truncated: false,
});

async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

const calls = { alert: 0, context: 0 };

type Section = () => Response | Promise<Response>;

// open renders the card at path with the answers for alert 7 and any other
// routes. Its graph, resources, snapshot and logs never answer unless given.
async function open(
  path: string,
  answers: {
    alert?: () => Response;
    context?: Context;
    state?: 'firing' | 'no_data';
    graph?: Section;
    resources?: Section;
    snapshot?: Section;
    logs?: Section;
    routes?: Routes;
  } = {},
) {
  calls.alert = 0;
  calls.context = 0;
  fetchStub({
    ...signedIn,
    'GET /api/v1/dashboard': () => json(200, dashboard(answers.state ?? 'firing')),
    'GET /api/v1/alerts/7': () => {
      calls.alert++;
      return (answers.alert ?? (() => json(200, alert())))();
    },
    'GET /api/v1/alerts/7/context': () => {
      calls.context++;
      return json(200, answers.context ?? context());
    },
    'GET /api/v1/alerts/7/graph': answers.graph ?? pending,
    'GET /api/v1/alerts/7/resources': answers.resources ?? pending,
    'GET /api/v1/alerts/7/snapshot': answers.snapshot ?? pending,
    'GET /api/v1/alerts/7/logs': answers.logs ?? pending,
    'GET /api/v1/silences': pending,
    ...answers.routes,
  });
  const r = render(
    <MemoryRouter initialEntries={[path]}>
      <App />
    </MemoryRouter>,
  );
  await tick(0);
  return r.container;
}

// href is the target of the link named name.
const href = (name: string) => screen.getByRole('link', { name }).getAttribute('href');

beforeEach(async () => {
  await initI18n('en');
  vi.useFakeTimers({
    now: new Date(now),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('Card renders hostile text as text', async () => {
  const container = await open('/a/7', {
    alert: () =>
      json(
        200,
        alert({
          labels: { alertname: 'KubePodCrashLooping', pod: '<img src=x onerror=alert(1)>' },
          annotations: { description: '<script>alert(1)</script> see https://wiki.example.com/r' },
        }),
      ),
    // As if the server had failed to filter the links.
    context: context({ links: { runbook: 'javascript:alert(1)', generator: 'javascript:alert(1)', grafana: '' } }),
  });
  expect(container.querySelector('img')).toBe(null);
  expect(container.querySelector('script')).toBe(null);
  expect(screen.getByText('<img src=x onerror=alert(1)>', { selector: '.label-value' })).toBeTruthy();
  expect(screen.getByText('<script>alert(1)</script> see', { exact: false })).toBeTruthy();
  // Every link that does not stay on this site: only the one from the description.
  const external = [...container.querySelectorAll('main a')].filter((a) => !a.getAttribute('href')?.startsWith('/'));
  expect(external.map((a) => a.getAttribute('href'))).toEqual(['https://wiki.example.com/r']);
  // A link that is there but not http(s) stays as text.
  expect(screen.getByText('Runbook').closest('a')).toBe(null);
  expect(screen.getByText('Source').closest('a')).toBe(null);
});

// facts are the rows of the findings panel, label and text.
function facts(container: HTMLElement): string[][] {
  return [...container.querySelectorAll('.findings dt')].map((dt) => [
    dt.textContent ?? '',
    dt.nextElementSibling?.textContent ?? '',
  ]);
}

test('Card leads with the path, the summary and where the alert fires, each part named', async () => {
  const container = await open('/a/7');
  const crumbs = within(screen.getByRole('navigation', { name: 'Path' }));
  expect(crumbs.getAllByRole('link').map((a) => [a.textContent, a.getAttribute('href')])).toEqual([
    ['Alerts', '/alerts'],
    ['prod-1', '/alerts?cluster=prod-1'],
    // The same app name in another namespace is another app.
    ['shop/checkout', '/alerts?cluster=prod-1&app=checkout&label.namespace=shop'],
  ]);
  expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('shop/checkout: Pod is crash looping');
  expect(document.title).toBe('checkout: KubePodCrashLooping, prod-1');
  expect(screen.getByText('12m')).toBeTruthy();
  expect(screen.getByText('started 14:48')).toBeTruthy();
  expect(container.querySelector('.meta')?.textContent).toBe(
    'alert KubePodCrashLooping | cluster prod-1 | pod checkout-1 | owner team-checkout',
  );
});

// The title has the node: the line under it does not say it again.
test('Card names the node of an alert without an app or a pod', async () => {
  const container = await open('/a/7', { alert: () => json(200, alert({ app: '', node: 'node-3', labels: {} })) });
  expect(href('node-3')).toBe('/alerts?cluster=prod-1&node=node-3');
  expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('node-3: Pod is crash looping');
  expect(document.title).toBe('node-3: KubePodCrashLooping, prod-1');
  expect(container.querySelector('.meta')?.textContent).toBe('alert KubePodCrashLooping | cluster prod-1');
});

// With an app the title has no room for the node.
test('Card names the node of an alert of an app on a node', async () => {
  const container = await open('/a/7', {
    alert: () => json(200, alert({ node: 'node-3', labels: { namespace: 'shop' } })),
  });
  expect(container.querySelector('.meta')?.textContent).toBe(
    'alert KubePodCrashLooping | cluster prod-1 | node node-3',
  );
});

test('Card shows the marks of a rule as bold and code, and none in a title', async () => {
  const container = await open('/a/7', {
    alert: () =>
      json(200, alert({ annotations: { summary: 'Pod of **checkout** is down', description: 'See `kubectl get pods`' } })),
    context: context({ nearby: [brief(3, '14:40', 'TargetDown', { title: '`api` is **down**' })] }),
  });
  expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('Pod of checkout is down');
  expect(container.querySelector('.findings code')?.textContent).toBe('kubectl get pods');
  expect(container.querySelector('.nearby .row b')?.textContent).toBe('api is down');
});

// A reporter's alert names its target in exported_pod, as the snapshot does.
test('Card names the exported pod of an alert over the pod that reported it', async () => {
  const container = await open('/a/7', {
    alert: () =>
      json(200, alert({ labels: { alertname: 'KubePodCrashLooping', pod: 'vmagent-0', exported_pod: 'checkout-2' } })),
  });
  expect(container.querySelector('.meta')?.textContent).toBe(
    'alert KubePodCrashLooping | cluster prod-1 | pod checkout-2',
  );
});

// Without a pod or a node the alert is about its workload: the subtitle
// names it by its kind.
test('Card names the workload of an alert without a pod or a node', async () => {
  const container = await open('/a/7', {
    alert: () =>
      json(200, alert({ app: '', labels: { alertname: 'KubeDeploymentReplicasMismatch', namespace: 'shop', deployment: 'checkout' } })),
  });
  expect(container.querySelector('.meta')?.textContent).toBe(
    'alert KubePodCrashLooping | cluster prod-1 / namespace shop | Deployment checkout',
  );
  expect(screen.getByText('checkout', { selector: '.meta .mono' })).toBeTruthy();
});

test('Card sums up the findings and links where to go next', async () => {
  const container = await open('/a/7');
  expect(facts(container)).toEqual([
    ['Crashes', 'OOMKilled x4, across all pods'],
    ['Deploy', 'none in 1\u00a0h'],
    ['Earlier', '3 times, usually 6m'],
    ['Silenced', 'no'],
  ]);
  expect(href('Runbook')).toBe('https://wiki.example.com/runbook');
  expect(href('Rule')).toBe('/rules?cluster=prod-1&q=KubePodCrashLooping');
  // The links the alert lacks are left out.
  expect(screen.queryByText('Grafana')).toBe(null);
  expect(screen.queryByText('Generator')).toBe(null);
  expect(screen.queryByText('Kibana')).toBe(null);
});

test('Card shows the description under the findings, the summary only in the title', async () => {
  const container = await open('/a/7', {
    alert: () =>
      json(200, alert({ annotations: { summary: 'Pod is crash looping', description: 'checkout ran out of memory' } })),
  });
  expect(container.querySelector('.findings .clamp')?.textContent).toBe('checkout ran out of memory');
  expect(screen.getAllByText('Pod is crash looping', { exact: false })).toHaveLength(1);
});

test.each([
  ['a summary alone', { summary: 'Pod is crash looping' }],
  ['a description that repeats the summary', { summary: 'Pod is crash looping', description: 'Pod is crash looping' }],
])('Card shows no text block for an alert with %s', async (_, annotations) => {
  const container = await open('/a/7', { alert: () => json(200, alert({ annotations })) });
  expect(container.querySelector('.clamp')).toBe(null);
});

test('Card titles an alert without a summary by its alertname, and names it once', async () => {
  const container = await open('/a/7', { alert: () => json(200, alert({ annotations: {}, silenced_by: ['s1'] })) });
  expect(screen.getByRole('heading', { level: 1 }).textContent?.trim()).toBe('shop/checkout: KubePodCrashLooping');
  expect(container.querySelector('.meta')?.textContent).toBe(
    'cluster prod-1 | pod checkout-1 | owner team-checkout',
  );
  const named = [...container.querySelectorAll('.top h1, .top .meta')].filter((e) =>
    e.textContent?.includes('KubePodCrashLooping'),
  );
  expect(named).toHaveLength(1);
  // Its silences are still on their way.
  expect(facts(container).map(([label]) => label)).toEqual(['Crashes', 'Deploy', 'Earlier']);
});

test('Card has no snapshot facts for an alert without a target', async () => {
  const container = await open('/a/7', {
    alert: () => json(200, alert({ hint: { no_target: 'not found' }, snapshot_status: 'no_target' })),
  });
  expect(facts(container)).toEqual([
    ['Earlier', '3 times, usually 6m'],
    ['Silenced', 'no'],
  ]);
});

test('Card tells the value of an alert without a target', async () => {
  const at = Date.parse('2026-12-18T14:59:00Z') / 1000;
  const container = await open('/a/7', {
    alert: () => json(200, alert({ hint: undefined, snapshot_status: 'no_target' })),
    graph: () =>
      json(200, {
        status: 'ok',
        graph: {
          query: 'up',
          op: '<',
          threshold: 1,
          windows: [
            {
              start: '2026-12-18T14:18:00Z',
              end: now,
              step: 30e9,
              series: [{ labels: {}, points: [[at, 1], [at + 30, 0]] }],
              total: 1,
            },
          ],
          taken_at: now,
        },
      }),
  });
  expect(facts(container)[0]).toEqual(['Value', '0 < 1 at 14:59, falling']);
});

// snapshot is a snapshot answer of status with logs and pods as its parts,
// taken by pod.
const snapshot =
  (status: 'ok' | 'failed' | 'no_target', logs: Part<LogView[]>, pod = 'checkout-1', pods: Part<PodsView> = { status: 'skipped' }) =>
  () =>
    json(200, {
      status,
      queue_position: 0,
      snapshot: {
        id: 3,
        status,
        taken_at: '2026-12-18T14:49:00Z',
        data: {
          version: 1,
          taken_at: '2026-12-18T14:49:00Z',
          after_resolve: false,
          target: { kind: 'pod', namespace: 'shop', name: pod, focus: pod },
          pods,
          node: { status: 'skipped' },
          services: { status: 'skipped' },
          events: { status: 'skipped' },
          owner: { status: 'skipped' },
          logs,
        },
      },
    });

test('Card words the log tail and the logs of the snapshot apart from every other line', async () => {
  const container = await open('/a/7', {
    snapshot: snapshot('ok', {
      status: 'ok',
      data: [
        { pod: 'checkout-1', container: 'app', previous: true, text: 'boot\nout of memory' },
        { pod: 'checkout-1', container: 'app', text: 'starting' },
      ],
    }),
  });
  const tail = container.querySelector('.findings figcaption span');
  const titles = [...container.querySelectorAll('#snapshot-logs ~ figure figcaption')];
  expect(titles.map((f) => f.textContent)).toEqual(['checkout-1/app (previous run)', 'checkout-1/app (current)']);
  // The blocks with text of the card: headings, paragraphs and captions.
  const blocks = [...container.querySelectorAll('h1, h2, h3, p, figcaption, figcaption span')];
  for (const el of [tail, ...titles]) {
    const text = el?.textContent ?? '';
    expect(text).not.toBe('');
    const others = blocks
      .filter((b) => b !== el && !b.contains(el) && !el?.contains(b))
      .map((b) => b.textContent?.trim() ?? '')
      .filter(Boolean);
    expect(others.filter((o) => o.includes(text) || text.includes(o))).toEqual([]);
  }
});

test("Card tells a snapshot taken by another pod than the alert's", async () => {
  await open('/a/7', { snapshot: snapshot('ok', { status: 'skipped' }, 'checkout-2') });
  expect(screen.getByText('Shared snapshot: taken by pod shop/checkout-2')).toBeTruthy();
});

test('Card shows the end of the first log of the snapshot and links the whole of it', async () => {
  const lines = Array.from({ length: 30 }, (_, i) => `line ${i + 1}`);
  const container = await open('/a/7', {
    snapshot: snapshot('ok', {
      status: 'ok',
      data: [
        { pod: 'checkout-1', container: 'app', previous: true, text: lines.join('\n') },
        { pod: 'checkout-1', container: 'app', text: 'starting' },
      ],
    }),
    logs: () => json(200, { status: 'pending', logs: { link: 'https://kibana.example.com/app/discover' } }),
  });
  const tail = container.querySelector('.findings figure');
  expect(tail?.querySelector('figcaption span')?.textContent).toBe('last 10 log lines of checkout-1/app, previous run');
  expect(tail?.querySelector('pre')?.textContent).toBe(lines.slice(20).join('\n'));
  expect(href('whole log')).toBe('#snapshot-logs');
  expect(container.querySelector('#snapshot-logs')?.textContent).toBe('Logs at the snapshot');
  expect(href('Kibana')).toBe('https://kibana.example.com/app/discover');
});

test("Card counts the crashes of the alert's pod from its snapshot", async () => {
  const pods: PodsView = {
    total: 2,
    pods: [
      {
        namespace: 'shop',
        name: 'checkout-1',
        problem: true,
        containers: [
          {
            name: 'app',
            ready: false,
            restart_count: 3,
            last_terminated: { reason: 'OOMKilled', exit_code: 137 },
            limits: { memory: '32Mi' },
          },
        ],
      },
      {
        namespace: 'shop',
        name: 'checkout-2',
        problem: true,
        containers: [{ name: 'app', ready: false, restart_count: 1 }],
      },
    ],
  };
  const container = await open('/a/7', {
    snapshot: snapshot('ok', { status: 'skipped' }, 'checkout-1', { status: 'ok', data: pods }),
  });
  expect(facts(container).slice(0, 2)).toEqual([
    ['Crashes', 'OOMKilled x3, exit 137'],
    ['Limit', '32Mi'],
  ]);
});

test('Card marks on the resource charts when a container of the snapshot died', async () => {
  const start = Date.parse('2026-12-18T14:58:00Z') / 1000;
  const last_terminated = { reason: 'OOMKilled', exit_code: 137, finished_at: '2026-12-18T14:58:20Z' };
  const containers = [{ name: 'app', ready: true, restart_count: 1, last_terminated }];
  const pods: PodsView = { total: 1, pods: [{ namespace: 'shop', name: 'checkout-1', problem: true, containers }] };
  await open('/a/7', {
    snapshot: snapshot('ok', { status: 'skipped' }, 'checkout-1', { status: 'ok', data: pods }),
    resources: () =>
      json(200, {
        status: 'ok',
        lines: [{ pod: 'checkout-1', container: 'app' }],
        windows: [{ start, end: start + 60, step: 60, memory: [[1, 1]], cpu: [[1, 1]], throttling: [[null, null]] }],
      }),
  });
  expect(screen.getByText('OOMKilled 14:58:20')).toBeTruthy();
});

// The restarts went on since the snapshot: its findings say of when they are.
test('Card tells of when the findings of the snapshot are', async () => {
  const container = await open('/a/7', { snapshot: snapshot('ok', { status: 'skipped' }) });
  expect(container.querySelector('.findings h2 + p')?.textContent).toBe(
    'from the snapshot taken at 14:49 (11m ago)',
  );
});

// It is fetched once: how long ago would freeze on an open page.
test('Card dates the findings of a resolved alert without how long ago', async () => {
  const container = await open('/a/7', {
    alert: () => json(200, alert({ status: 'resolved', ends_at: '2026-12-18T14:54:00Z', resolved_by: 'am' })),
    snapshot: snapshot('ok', { status: 'skipped' }),
  });
  expect(container.querySelector('.findings h2 + p')?.textContent).toBe('from the snapshot taken at 14:49');
});

// The restarts come with the alert, their date with the snapshot. A resolved
// alert is fetched once: taken again, its snapshot would date the old ones.
test('Card asks for the alert again once its snapshot was taken again', async () => {
  let again = false;
  const container = await open('/a/7', {
    alert: () =>
      json(
        200,
        alert({
          status: 'resolved',
          ends_at: '2026-12-18T14:54:00Z',
          resolved_by: 'am',
          snapshot_id: again ? 4 : 3,
          hint: { pods: 1, restarts: again ? 9 : 4 },
        }),
      ),
    snapshot: async () => {
      const s = (await snapshot(again ? 'ok' : 'failed', { status: 'skipped' })().json()) as SnapshotResponse;
      return json(200, again && s.snapshot ? { ...s, snapshot: { ...s.snapshot, id: 4, taken_at: '2026-12-18T14:59:00Z' } } : s);
    },
    routes: {
      'POST /api/v1/alerts/7/snapshot': () => {
        again = true;
        return json(202, { status: 'pending', queue_position: 0 });
      },
    },
  });
  const of = () => [facts(container)[0]?.[1], container.querySelector('.findings h2 + p')?.textContent];
  expect(of()).toEqual(['restarts 4', 'from the snapshot taken at 14:49']);
  expect(calls.alert).toBe(1);

  fireEvent.click(screen.getByRole('button', { name: 'Retry snapshot' }));
  await tick(0);
  await tick(0);
  expect(of()).toEqual(['restarts 9', 'from the snapshot taken at 14:59']);
  expect(calls.alert).toBe(2);
});

test('Card dates no findings that are not of the snapshot', async () => {
  const container = await open('/a/7', {
    alert: () => json(200, alert({ hint: { no_target: 'not found' } })),
    snapshot: snapshot('no_target', { status: 'skipped' }),
  });
  expect(facts(container).map(([label]) => label)).toEqual(['Earlier', 'Silenced']);
  expect(container.querySelector('.findings')?.textContent).not.toContain('snapshot');
});

// Its source left the config: ends_at is when it was last seen.
test('Card does not say how long an alert lasted whose end is not known', async () => {
  const container = await open('/a/7', {
    alert: () =>
      json(200, alert({ status: 'resolved', ends_at: '2026-12-18T14:54:00Z', resolved_by: 'source_removed' })),
  });
  expect(screen.getByText('last seen 14:54')).toBeTruthy();
  expect(facts(container).map(([label]) => label)).not.toContain('Fired');
  expect(container.textContent).not.toContain('lasted');
});

test('Card marks a flapping alert', async () => {
  const container = await open('/a/7', { alert: () => json(200, alert({ starts_24h: 4 })) });
  expect(container.querySelector('.top .badge.notice')?.textContent).toBe('flapping: 4 in 24\u00a0h');
  cleanup();
  await open('/a/7', { alert: () => json(200, alert({ starts_24h: 2 })) });
  expect(document.querySelector('.top .badge.notice')).toBe(null);
});

// The container label of a reporter's alert is of the reporter (its settings
// list it), and so is the pod.
test('Card takes the exporter of a metric for no pod of the alert', async () => {
  const labels = {
    alertname: 'KubeDeploymentReplicasMismatch',
    namespace: 'shop',
    container: 'kube-state-metrics',
    pod: 'kube-state-metrics-0',
    deployment: 'checkout',
  };
  const container = await open('/a/7', {
    alert: () => json(200, alert({ labels })),
    snapshot: snapshot('ok', { status: 'ok', data: [{ pod: 'checkout-1', container: 'app', text: 'boot' }] }),
    routes: {
      'GET /api/v1/settings': () =>
        json(200, { severity_order: ['critical', 'warning', 'info'], reporter_containers: ['kube-state-metrics'] }),
    },
  });
  expect(container.querySelector('.meta')?.textContent).toContain('| Deployment checkout');
  expect(container.querySelector('.findings figcaption span')?.textContent).toBe('last 1 log line of checkout-1/app');
  expect(screen.queryByText(/^Shared snapshot|^Snapshot shared/)).toBe(null);
});

// A pod that waits for its image has no log: a neighbor's tells nothing of it.
test('Card leads with no log of a neighbor when the pod waits to start', async () => {
  const container = await open('/a/7', {
    alert: () => json(200, alert({ hint: { pods: 2, waiting: { reason: 'ImagePullBackOff' } } })),
    snapshot: snapshot('ok', { status: 'ok', data: [{ pod: 'checkout-2', container: 'app', text: 'all is well' }] }),
  });
  expect(container.querySelector('#snapshot-logs')).toBeTruthy();
  expect(container.querySelector('.findings figure')).toBe(null);
});

// Facts the card does not have leave no trace: no log box, no row without text.
test.each([
  ['queued', () => json(200, { status: 'pending', queue_position: 2 })],
  ['failed', snapshot('failed', { status: 'error', error: 'no access' })],
  ['without logs', snapshot('ok', { status: 'skipped' })],
  ['with empty logs', snapshot('ok', { status: 'ok', data: [] })],
])('Card shows no empty findings for a snapshot %s', async (_, answer) => {
  const container = await open('/a/7', {
    alert: () => json(200, alert({ hint: undefined })),
    context: context({ earlier: noEarlier }),
    snapshot: answer,
  });
  const findings = container.querySelector('.findings');
  expect(findings?.querySelector('figure, pre, .clamp')).toBe(null);
  expect(facts(container)).toEqual([['Silenced', 'no']]);
  expect([...(findings?.querySelectorAll('p, dd') ?? [])].filter((e) => !e.textContent?.trim())).toEqual([]);
});

test('Card puts the findings first and what else fired last, folded', async () => {
  const container = await open('/a/7');
  expect([...container.querySelectorAll('.card h2')].map((h) => h.textContent)).toEqual([
    'Findings',
    'Graph',
    'Snapshot',
    'Logs around the start',
    'History of this alert in app shop/checkout',
    'What else started at this time (±15\u00a0min): 2',
  ]);
  const last = container.querySelector('.card')?.lastElementChild;
  expect(last?.querySelector(':scope > details')?.hasAttribute('open')).toBe(false);
});

test('Card puts the resources of the pods between the graph and the snapshot', async () => {
  const container = await open('/a/7', {
    alert: () => json(200, alert({ labels: {}, hint: { pods: 1, waiting: { reason: 'ImagePullBackOff' } } })),
    resources: () => json(200, { status: 'no_data', lines: [], total: 0, windows: [] }),
  });
  const titles = [...container.querySelectorAll('.card h2')].map((h) => h.textContent);
  expect(titles.slice(1, 4)).toEqual(['Graph', 'Pod resources', 'Snapshot']);
  expect(screen.getByText('No metrics: the container did not start (ImagePullBackOff)')).toBeTruthy();
});

// Which pod waits is told by the snapshot, not by the summary of all its pods.
test("Card tells why the alert's own pod has no metrics, not why another has none", async () => {
  const p = (name: string, waiting: boolean) => ({
    namespace: 'shop',
    name,
    problem: waiting,
    containers: [{ name: 'app', ready: !waiting, restart_count: 0, ...(waiting && { state: 'waiting', state_reason: 'ImagePullBackOff' }) }],
  });
  const show = (waits: string) => {
    const pods = ['checkout-1', 'checkout-2'].map((n) => p(n, n === waits));
    return open('/a/7', {
      alert: () => json(200, alert({ hint: { pods: 2, waiting: { reason: 'ImagePullBackOff' } } })),
      resources: () => json(200, { status: 'no_data', lines: [], total: 1, windows: [] }),
      snapshot: snapshot('ok', { status: 'skipped' }, waits, { status: 'ok', data: { total: 2, pods } }),
    });
  };
  await show('checkout-1');
  expect(screen.getByText('No metrics of checkout-1: the container did not start (ImagePullBackOff)')).toBeTruthy();
  cleanup();
  await show('checkout-2');
  expect(screen.getByText('No metrics of checkout-1 for this time')).toBeTruthy();
});

test('Card sets its sections apart as panels and the parts of the snapshot under them', async () => {
  await initI18n('ru');
  const container = await open('/a/7', {
    snapshot: snapshot('ok', { status: 'ok', data: [{ pod: 'checkout-1', container: 'app', text: 'boot' }] }),
  });
  const level = (n: number) => screen.getAllByRole('heading', { level: n }).map((h) => h.textContent);
  expect(level(1)).toEqual(['shop/checkout: Pod is crash looping']);
  expect(level(2)).toEqual([
    'Вывод',
    'График',
    'Снимок',
    'Логи вокруг начала',
    'История этого алерта в приложении shop/checkout',
    'Что ещё началось в это время (±15\u00a0мин): 2',
  ]);
  expect(level(3)).toEqual(['Логи на момент снимка']);
  // Each section is a panel headed by its title.
  const sections = [...container.querySelectorAll('.card > section:not(.top)')];
  expect(sections.map((s) => s.classList.contains('panel'))).toEqual([true, true, true, true, true, true]);
  expect(sections.map((s) => s.firstElementChild?.tagName)).toEqual(['H2', 'H2', 'H2', 'H2', 'H2', 'H2']);
});

// The name reads apart from the value: each in its own element for its look.
test('Card lists the labels, each name apart from its value', async () => {
  const container = await open('/a/7');
  const items = [...container.querySelectorAll('.top .labels li')];
  expect(items.map((li) => [...li.children].map((c) => `${c.className}:${c.textContent}`))).toContainEqual([
    'label-name:namespace',
    'label-op:=',
    'label-value:shop',
  ]);
  // Copied, a label reads the way a query writes it.
  expect(items.map((li) => li.textContent)).toContain('namespace=shop');
});

test('Card marks the alert of a no_data cluster', async () => {
  await open('/a/7', { state: 'no_data' });
  expect(screen.getAllByText('state unknown').length).toBeGreaterThan(0);
});

// The alert and its neighbour ended with the heartbeat, another before it.
test('Card doubts the alerts that ended with the heartbeat of their cluster', async () => {
  const ended = (time: string) => ({ status: 'resolved' as const, ends_at: `2026-12-18T${time}:00Z` });
  await open('/a/7', {
    alert: () => json(200, alert({ starts_at: '2026-12-18T10:00:00Z', ...ended('14:01') })),
    context: {
      ...context(),
      nearby: [
        brief(8, '09:58', 'EndedWith', ended('13:59')),
        brief(9, '09:59', 'EndedBefore', ended('12:00')),
      ],
    },
    routes: { 'GET /api/v1/dashboard': () => json(200, dashboard('no_heartbeat', '2026-12-18T14:00:00Z')) },
  });
  const doubted = (el: Element | null) => el?.textContent.includes('state unknown');
  expect(doubted(document.querySelector('.card .line'))).toBe(true);
  expect([8, 9].map((id) => doubted(document.querySelector(`a[href="/a/${id}"]`)))).toEqual([true, false]);
});

test('Card says when the alert is gone', async () => {
  await open('/a/7', { alert: () => json(404, { error: 'not found' }) });
  expect(screen.getByText('Deleted by the retention period or never existed')).toBeTruthy();
  expect(calls.context).toBe(0);
});

test('Card says an id that is not a number does not exist', async () => {
  await open('/a/abc', { routes: { 'GET /api/v1/alerts/abc': () => json(400, { error: 'invalid id' }) } });
  expect(screen.getByText('Deleted by the retention period or never existed')).toBeTruthy();
  expect(screen.queryByRole('button', { name: 'Try again' })).toBe(null);
});

test.each([404, 400])('Card takes a %i of a proxy for a failed load, not for a missing alert', async (status) => {
  let up = false;
  await open('/a/7', {
    alert: () => (up ? json(200, alert()) : new Response('<h1>nginx</h1>', { status })),
  });
  expect(screen.queryByText('Deleted by the retention period or never existed')).toBe(null);
  up = true;
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect(screen.getByRole('heading', { level: 1 })).toBeTruthy();
});

test('Card offers a retry when the first load fails', async () => {
  let fail = true;
  await open('/a/7', { alert: () => (fail ? json(500, { error: 'internal error' }) : json(200, alert())) });
  expect(screen.getByRole('alert').textContent).toBe('Could not load the data.');
  fail = false;
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect(screen.getByRole('heading', { level: 1 })).toBeTruthy();
});

test('Card links the firings of the alert its chat link counted, the alert among them', async () => {
  await open('/a/7?more=3&upto=2026-12-18T14%3A55%3A00.000Z', {
    alert: () => json(200, alert({ fingerprint: '0123456789abcdef' })),
  });
  expect(screen.getByText('3 more firings of this alert', { exact: false })).toBeTruthy();
  const all = screen.getByRole('link', { name: 'all 4' });
  expect(all.getAttribute('data-count')).toBe('4');
  // Started up to the resolve of the chat link, which the link counted.
  expect(all.getAttribute('href')).toBe(
    '/alerts?source=am-prod-1&fingerprint=0123456789abcdef&started_to=2026-12-18T14%3A55%3A00.000Z&inhibited=include&silenced=include',
  );
});

test('Card links the firings of an old chat link up to its first load, however often it polls', async () => {
  await open('/a/7?more=3', { alert: () => json(200, alert({ fingerprint: '0123456789abcdef' })) });
  const want =
    '/alerts?source=am-prod-1&fingerprint=0123456789abcdef&started_to=2026-12-18T15%3A00%3A00.000Z&inhibited=include&silenced=include';
  expect(href('all 4')).toBe(want);
  await tick(15_000);
  expect(calls.alert).toBe(2);
  expect(href('all 4')).toBe(want);
});

test('Card lists the nearby alerts as given, oldest first', async () => {
  await open('/a/7');
  // The heading outside the toggle, for heading navigation; the list folded.
  const heading = screen.getByRole('heading', { name: 'What else started at this time (±15\u00a0min): 2' });
  expect(heading.closest('summary')).toBe(null);
  const toggle = screen.getByText('Show 2', { selector: 'summary' });
  const nearby = toggle.closest('details');
  expect(nearby?.open).toBe(false);
  expect(heading.parentElement?.contains(nearby ?? null)).toBe(true);
  // Open, the toggle offers to hide the list, not to show it.
  fireEvent.click(toggle);
  await tick(0);
  expect([nearby?.open, toggle.textContent]).toEqual([true, 'Hide']);
  fireEvent.click(toggle);
  await tick(0);
  expect([nearby?.open, toggle.textContent]).toEqual([false, 'Show 2']);
  const rows = [...(nearby?.querySelectorAll('ul a') ?? [])];
  expect(rows.map((a) => a.getAttribute('href'))).toEqual(['/a/3', '/a/4']);
  expect(rows[1]?.textContent).toContain('silenced');
  expect(screen.queryByText('repeats daily', { exact: false })).toBe(null);
});

// The rows line up in columns: a row without an object or a hint keeps their
// cells empty, and the status badges share one cell.
test('Card gives every row of its lists the same cells', async () => {
  const container = await open('/a/7', {
    context: context({
      nearby: [
        brief(3, '14:40', 'TargetDown', { app: '', namespace: '', silenced: true }),
        brief(4, '14:50', 'HighErrorRate', { hint: { no_target: 'boom' } }),
      ],
    }),
  });
  const cells = [...container.querySelectorAll('.rows .row')].map((r) =>
    [...r.children].map((c) => c.textContent),
  );
  expect(cells).toEqual([
    ['09:00', 'warning', 'resolved', 'KubePodCrashLooping', 'shop/checkout', ''],
    ['14:40', 'warning', 'firingsilenced', 'TargetDown', '', ''],
    ['14:50', 'warning', 'firing', 'HighErrorRate', 'shop/checkout', 'snapshot not taken'],
  ]);
});

// R1: each count leads to the alerts it counts, started in the window as the
// API gave it, to the microsecond.
test('Card links the alerts started in the window, here and in other clusters', async () => {
  await open('/a/7');
  fireEvent.click(screen.getByText('Show 2', { selector: 'summary' }));
  await tick(0);
  const window = screen.getByRole('link', { name: 'all 3 started in prod-1 from 14:28 to 14:58' });
  expect(window.dataset.count).toBe('3');
  expect(window.getAttribute('href')).toBe(
    '/alerts?cluster=prod-1&started_from=2026-12-18T14%3A28%3A00.123456Z&started_to=2026-12-18T14%3A58%3A00.123456Z&inhibited=include&silenced=include',
  );
  const section = window.closest('section');
  expect(section?.textContent).toContain('in other clusters: prod-2 5');
  // Inhibited alerts of other clusters are not counted: the link leaves them out.
  const other = screen.getByRole('link', { name: 'prod-2 5' });
  expect(other.dataset.count).toBe('5');
  expect(other.getAttribute('href')).toBe(
    '/alerts?cluster=prod-2&started_from=2026-12-18T14%3A28%3A00.123456Z&started_to=2026-12-18T14%3A58%3A00.123456Z&silenced=include',
  );
});

test('Card lists the other clusters apart, most first, without a window link when none started here', async () => {
  await open('/a/7', {
    context: context({
      started_here: 0,
      other_clusters: [
        { cluster: 'prod-3', count: 5 },
        { cluster: 'prod-2', count: 2 },
      ],
    }),
  });
  fireEvent.click(screen.getByText('Show 2', { selector: 'summary' }));
  await tick(0);
  const section = screen.getByRole('link', { name: 'prod-3 5' }).closest('section');
  expect(section?.textContent).toContain('in other clusters: prod-3 5, prod-2 2');
  expect(screen.queryByText('started in prod-1', { exact: false })).toBe(null);
});

test('Card keeps a reason for no target it has no words for in the title of a nearby alert', async () => {
  await open('/a/7', {
    context: context({ nearby: [brief(3, '14:40', 'TargetDown', { hint: { no_target: 'boom' } })] }),
  });
  expect(screen.getByText('snapshot not taken').title).toBe('boom');
});

test('Card says when nothing else started nearby and when the alert repeats daily', async () => {
  await open('/a/7', {
    context: context({ nearby: [], started_here: 1, other_clusters: [], daily_at: '2026-12-18T14:48:00Z' }),
  });
  // Nothing to unfold: the line says so at once.
  const section = screen.getByRole('heading', { name: 'What else started at this time (±15\u00a0min): 0' }).parentElement;
  expect(section?.querySelector('details')).toBe(null);
  expect(screen.getByText('Nothing else in this window')).toBeTruthy();
  expect(screen.getByText('repeats daily around 14:48')).toBeTruthy();
  // Nothing in other clusters: no link to an empty list.
  expect(screen.queryByText('in other clusters', { exact: false })).toBe(null);
});

test('Card says nothing else started nearby but links the other clusters that had alerts', async () => {
  await open('/a/7', { context: context({ nearby: [], started_here: 1 }) });
  expect(screen.getByText('Nothing else in this window')).toBeTruthy();
  expect(screen.getByRole('link', { name: 'prod-2 5' }).dataset.count).toBe('5');
});

test('Card sums up the earlier firings', async () => {
  await open('/a/7');
  expect(screen.getByText('3 times over the retention, usually 6m, 3 resolved', { exact: false })).toBeTruthy();
  const earlier = screen.getByRole('heading', { name: 'History of this alert in app shop/checkout' }).parentElement;
  expect([...(earlier?.querySelectorAll('ul a') ?? [])].map((a) => a.getAttribute('href'))).toEqual(['/a/5']);
});

// In the middle of an upgrade a new page asks an old server.
test('Card leaves out of the history how many resolved when the server does not tell', async () => {
  await open('/a/7', { context: context({ earlier: { ...context().earlier, resolved: undefined } }) });
  expect(screen.getByText(/^3 times over/).textContent).toBe('3 times over the retention, all 3');
});

// R1: "all N" leads to the N earlier firings, matched as the history matches
// them, started before the alert to the microsecond.
test.each([
  [
    'app in its namespace',
    {},
    '/alerts?cluster=prod-1&app=checkout&alertname=KubePodCrashLooping&label.namespace=shop&started_to=2026-12-18T14%3A47%3A59.999999Z&inhibited=include&silenced=include',
  ],
  [
    'node',
    { app: '', node: 'node-1', labels: { alertname: 'KubePodCrashLooping', namespace: 'shop' } },
    '/alerts?cluster=prod-1&alertname=KubePodCrashLooping&node=node-1&started_to=2026-12-18T14%3A47%3A59.999999Z&inhibited=include&silenced=include',
  ],
  [
    'fingerprint',
    { app: '', fingerprint: '0123456789abcdef' },
    '/alerts?cluster=prod-1&alertname=KubePodCrashLooping&fingerprint=0123456789abcdef&started_to=2026-12-18T14%3A47%3A59.999999Z&inhibited=include&silenced=include',
  ],
])('Card links all earlier firings of an alert by its %s', async (_, p, want) => {
  await open('/a/7', { alert: () => json(200, alert(p)) });
  const all = screen.getByRole('link', { name: 'all 3' });
  expect(all.dataset.count).toBe('3');
  expect(all.getAttribute('href')).toBe(want);
});

// The counted links read as Russian counts: one form for 1 and 21, another
// for 2, another for 5; "все" for every count but exactly 1, the chat
// banner's link too.
test.each([
  [1, '1 срабатывание', '1 алерт, начавшийся в prod-1 с 14:28 до 14:58'],
  [2, 'все 2 срабатывания', 'все 2 алерта, начавшиеся в prod-1 с 14:28 до 14:58'],
  [5, 'все 5 срабатываний', 'все 5 алертов, начавшиеся в prod-1 с 14:28 до 14:58'],
  [21, 'все 21 срабатывание', 'все 21 алерт, начавшиеся в prod-1 с 14:28 до 14:58'],
  [31, 'все 31 срабатывание', 'все 31 алерт, начавшиеся в prod-1 с 14:28 до 14:58'],
])('Card counts %i in its Russian links', async (n, earlier, window) => {
  await initI18n('ru');
  const c = context();
  await open(`/a/7?more=${n - 1}`, { context: { ...c, started_here: n, earlier: { ...c.earlier, count: n } } });
  fireEvent.click(screen.getByText('Показать 2', { selector: 'summary' }));
  await tick(0);
  const links = screen.getAllByRole('link', { name: earlier });
  expect(links.map((l) => l.dataset.count)).toEqual(n > 1 ? [String(n), String(n)] : [String(n)]);
  expect(screen.getByRole('link', { name: window }).dataset.count).toBe(String(n));
});

test('Card says in the history that the alert never fired before', async () => {
  const container = await open('/a/7', { context: context({ earlier: noEarlier }) });
  const earlier = screen.getByRole('heading', { name: 'History of this alert in app shop/checkout' }).parentElement;
  expect(earlier?.textContent).toBe('History of this alert in app shop/checkoutno earlier firings');
  expect(earlier?.querySelector('a')).toBe(null);
  expect(facts(container).map(([label]) => label)).not.toContain('Earlier');
});

test('Card polls a firing alert every 15 s', async () => {
  await open('/a/7');
  await tick(15_000);
  expect(calls).toEqual({ alert: 2, context: 2 });
});

test('Card fetches a resolved alert once', async () => {
  await open('/a/7', {
    alert: () => json(200, alert({ status: 'resolved', ends_at: '2026-12-18T14:54:00Z', resolved_by: 'am' })),
  });
  expect(screen.getByText('lasted 6m, until 14:54')).toBeTruthy();
  await tick(15_000);
  expect(calls).toEqual({ alert: 1, context: 1 });
});

test('Card shows the share text when the clipboard is missing', async () => {
  await open('/a/7');
  fireEvent.click(screen.getByRole('button', { name: 'Chat text' }));
  await tick(0);
  expect((screen.getByLabelText('Text to share') as HTMLInputElement).value).toBe(
    '[critical] shop/checkout (prod-1): Pod is crash looping, firing since Dec 18, 14:48 UTC. ' +
      `OOMKilled x4. ${window.location.origin}/a/7`,
  );
});

test('Card copies its link alone', async () => {
  await open('/a/7');
  fireEvent.click(screen.getByRole('button', { name: 'Link' }));
  await tick(0);
  expect((screen.getByLabelText('Link to share') as HTMLInputElement).value).toBe(`${window.location.origin}/a/7`);
});

test('Card offers a retry when its updates stop', async () => {
  let fail = false;
  await open('/a/7', { alert: () => (fail ? json(403, { error: 'forbidden' }) : json(200, alert())) });
  fail = true;
  await tick(15_000);
  expect(screen.getByRole('heading', { level: 1 })).toBeTruthy();
  expect(screen.getByText('Could not refresh the data.')).toBeTruthy();

  fail = false;
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect(screen.queryByText('Could not refresh the data.')).toBe(null);
});

const silence = (id: string, p: Partial<Silence> = {}): Silence => ({
  source: 'am-prod-1',
  id,
  matchers: [{ name: 'alertname', value: 'KubePodCrashLooping', is_regex: false, is_equal: true }],
  starts_at: '2026-12-18T14:50:00Z',
  ends_at: '2026-12-18T16:00:00Z',
  created_by: 'alice',
  comment: 'deploy of <b>checkout</b>',
  state: 'active',
  ...p,
});

test('Card of a silenced alert removes the silence and then offers to silence', async () => {
  const id = '0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40';
  const lists: string[] = [];
  const deleted: string[] = [];
  await open('/a/7', {
    // The first answer after the removal comes too early to tell of it.
    alert: () => json(200, alert(deleted.length && calls.alert > 2 ? {} : { state: 'suppressed', silenced_by: [id] })),
    routes: {
      'GET /api/v1/silences': (req) => {
        lists.push(new URL(req.url).search);
        // Another silence of the source is not this alert's.
        return json(200, { silences: [silence(id), silence('5d1c7e2a-3b4f-4a6e-8d9c-0f1e2a3b4c5d')], errors: [] });
      },
      [`DELETE /api/v1/silences/am-prod-1/${id}`]: (req) => {
        deleted.push(new URL(req.url).pathname);
        return new Response(null, { status: 204 });
      },
    },
  });
  expect(lists).toEqual(['?source=am-prod-1']);
  // Once, at the top with its actions.
  expect(screen.getAllByText('alice until 16:00', { exact: false })).toHaveLength(1);
  expect(screen.getByText('silenced by alice until 16:00')).toBeTruthy();
  expect(screen.queryByRole('button', { name: 'Silence' })).toBe(null);
  expect(screen.getByText('deploy of <b>checkout</b>')).toBeTruthy();

  const remove = async () => {
    fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove' }));
    await tick(0);
  };
  screen.getByRole('button', { name: 'Remove' }).focus();
  await remove();
  expect(deleted).toEqual([`/api/v1/silences/am-prod-1/${id}`]);
  expect(screen.queryByRole('dialog')).toBe(null);
  expect(calls.alert).toBe(2);
  await tick(15_000);
  expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Silence' }));

  // Silenced and removed again without the focus on the button, as by a click in
  // Safari: no later update takes the focus.
  deleted.length = 0;
  await tick(15_000);
  await remove();
  const main = screen.getByRole('main');
  expect(document.activeElement).toBe(main);
  main.blur();
  await tick(15_000);
  expect(document.activeElement).toBe(document.body);
});

// Its silence ended or was removed after the last poll of the alert, or its
// source fails to list it: without a silence to extend, Silence is what is left.
test('Card offers to silence a silenced alert none of whose silences is listed', async () => {
  const [old, id] = ['0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40', '5d1c7e2a-3b4f-4a6e-8d9c-0f1e2a3b4c5d'];
  let silenced_by = [old];
  let answer: (r: Response) => void = () => undefined;
  await open('/a/7', {
    alert: () => json(200, alert({ state: 'suppressed', silenced_by })),
    routes: { 'GET /api/v1/silences': () => new Promise<Response>((ok) => (answer = ok)) },
  });
  const buttons = () => screen.queryAllByRole('button', { name: /^(Silence|Extend|Remove)$/ }).map((b) => b.textContent);
  expect(buttons()).toEqual([]);
  answer(json(503, { error: 'unavailable' }));
  await tick(0);
  expect(buttons()).toEqual(['Silence']);
  await tick(15_000);
  answer(json(200, { silences: [], errors: [{ source: 'am-prod-1', error: 'alertmanager_unavailable' }] }));
  await tick(0);
  expect(buttons()).toEqual(['Silence']);

  // Silenced anew, it waits for a list that has the new silence.
  silenced_by = [id];
  await tick(15_000);
  expect(buttons()).toEqual([]);
  answer(json(200, { silences: [silence(id)], errors: [] }));
  await tick(0);
  expect(buttons()).toEqual(['Extend', 'Remove']);
});

test('Card extends a silence of the alert', async () => {
  const id = '0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40';
  let ends_at = '2026-12-18T16:00:00Z';
  await open('/a/7', {
    alert: () => json(200, alert({ state: 'suppressed', silenced_by: [id] })),
    routes: {
      'GET /api/v1/silences': () => json(200, { silences: [silence(id, { ends_at })], errors: [] }),
      'POST /api/v1/silences/preview': () =>
        json(200, { matched: 1, unanswered_peers: 0, alerts: [], confirm_reasons: [] }),
    },
  });
  fireEvent.click(screen.getByRole('button', { name: 'Extend' }));
  await tick(0);
  const dialog = screen.getByRole('dialog');
  expect((within(dialog).getByLabelText('Comment (required)') as HTMLTextAreaElement).value).toBe('deploy of <b>checkout</b>');
  // Edited in Alertmanager meanwhile: an hour past the old end would cut it.
  ends_at = '2026-12-18T20:00:00Z';
  await tick(15_000);
  expect(within(dialog).getByText('ends 21:00')).toBeTruthy();
  fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
  expect(screen.queryByRole('dialog')).toBe(null);
});

// The alert of a pod is muted by the silence of the pods alone: the other half
// is not among the silences of the alert.
test('Card removes and extends the silence of a deployment with its other half', async () => {
  const eq = (name: string, value: string) => ({ name, value, is_regex: false, is_equal: true });
  const [own, pods] = ['0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40', '5d1c7e2a-3b4f-4a6e-8d9c-0f1e2a3b4c5d'] as const;
  await open('/a/7', {
    alert: () => json(200, alert({ state: 'suppressed', silenced_by: [pods] })),
    routes: {
      'GET /api/v1/silences': () =>
        json(200, {
          silences: [
            silence(own, { matchers: [eq('namespace', 'shop'), eq('deployment', 'checkout')], pair_id: pods }),
            silence(pods, { matchers: [eq('namespace', 'shop'), { ...eq('pod', 'checkout-.+'), is_regex: true }], pair_id: own }),
          ],
          errors: [],
        }),
      'POST /api/v1/silences/preview': () =>
        json(200, { matched: 1, unanswered_peers: 0, alerts: [], confirm_reasons: [] }),
    },
  });
  expect(screen.getAllByText('silenced by alice until 16:00')).toHaveLength(1);
  for (const [action, says] of [
    ['Remove', 'Remove both silences of the deployment checkout'],
    ['Extend', 'This extends both silences of the deployment checkout'],
  ] as const) {
    fireEvent.click(screen.getByRole('button', { name: action }));
    await tick(0);
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText(says, { exact: false })).toBeTruthy();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
  }
});

test('Card shows the silences of the alert but no silence action to a user without the right', async () => {
  const id = '0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40';
  await open('/a/7', {
    alert: () => json(200, alert({ state: 'suppressed', silenced_by: [id] })),
    routes: {
      ...cannotSilence,
      'GET /api/v1/silences': () => json(200, { silences: [silence(id)], errors: [] }),
    },
  });
  expect(screen.getByText('silenced by alice until 16:00')).toBeTruthy();
  const actions = () => screen.queryAllByRole('button', { name: /^(Silence|Extend|Remove)/ });
  expect(actions()).toEqual([]);
  cleanup();
  await open('/a/7', { routes: cannotSilence });
  expect(actions()).toEqual([]);
});

// The history counts the alert in its app or on its node, not one pod: its
// title says where, apart from the banner that counts this alert alone.
test('Card names the scope of the history in its title', async () => {
  await initI18n('ru');
  await open('/a/7', { alert: () => json(200, alert({ app: '', node: 'node-3', labels: {} })) });
  expect(screen.getByRole('heading', { level: 2, name: 'История этого алерта на ноде node-3' })).toBeTruthy();
  cleanup();
  await open('/a/7', { alert: () => json(200, alert({ app: '', node: '', labels: {} })) });
  expect(screen.getByRole('heading', { level: 2, name: 'История этого алерта' })).toBeTruthy();
});

// A resolved alert without a snapshot still tells how long it fired and why
// it has no snapshot: its findings are not left empty.
test('Card tells how long a resolved alert fired and why it has no snapshot', async () => {
  await initI18n('ru');
  const container = await open('/a/7', {
    alert: () =>
      json(
        200,
        alert({ status: 'resolved', ends_at: '2026-12-18T14:58:00Z', snapshot_status: 'received_resolved', hint: undefined }),
      ),
  });
  const rows = facts(container);
  expect(rows).toContainEqual(['Горел', '10\u00a0мин (14:48 - 14:58)']);
  expect(rows).toContainEqual(['Снимок', 'не снят, алерт пришёл уже закрытым']);
});

// "Snapshots are off for its target" is one reason of several.
test.each([
  [{ no_target: 'no Kubernetes access configured' }, 'not taken: no Kubernetes access configured'],
  [{ no_target: 'invalid label pod' }, 'not taken: label pod is empty or invalid'],
  [{ no_target: 'policy' }, 'not taken: snapshots are off by a policy'],
  [{ no_target: 'no words for it' }, "not taken, snapshots are off for this alert's target"],
  [undefined, "not taken, snapshots are off for this alert's target"],
])('Card tells why the snapshot of an alert was skipped: %o', async (hint, want) => {
  const container = await open('/a/7', { alert: () => json(200, alert({ snapshot_status: 'skipped', hint })) });
  expect(facts(container)).toContainEqual(['Snapshot', want]);
});

test('Card has no fired or snapshot rows for a firing alert with its snapshot', async () => {
  const container = await open('/a/7');
  const labels = facts(container).map((r) => r[0]);
  expect(labels).not.toContain('Fired');
  expect(labels).not.toContain('Snapshot');
});
