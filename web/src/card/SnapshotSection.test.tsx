// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import i18n from 'i18next';
import { beforeEach, expect, test, vi } from 'vitest';
import type { Document, OwnerView, PodView, SnapshotResponse, SnapshotStatus, TargetView } from '../api/types';
import { initI18n } from '../i18n';
import { own } from '../lib/feed';
import { fetchStub, json } from '../test/fetchStub';
import { SnapshotSection } from './SnapshotSection';

const taken = '2026-12-18T14:49:00Z';

const problem: PodView = {
  namespace: 'shop',
  name: 'checkout-7d9f-x2',
  node: 'worker-1',
  phase: 'Running',
  problem: true,
  containers: [
    {
      name: 'app',
      ready: false,
      restart_count: 4,
      state: 'waiting',
      state_reason: 'CrashLoopBackOff',
      state_message: 'back-off 5m0s restarting failed container',
      last_terminated: { reason: 'OOMKilled', exit_code: 137, finished_at: '2026-12-18T14:47:00Z' },
      limits: { memory: '512Mi' },
    },
  ],
};

const healthy: PodView = {
  namespace: 'shop',
  name: 'checkout-7d9f-q1',
  node: 'worker-2',
  phase: 'Running',
  problem: false,
  containers: [{ name: 'app', ready: true, restart_count: 0, state: 'running' }],
};

const doc = (p: Partial<Document> = {}): Document => ({
  version: 1,
  taken_at: taken,
  after_resolve: false,
  target: {
    kind: 'workload',
    namespace: 'shop',
    name: 'checkout',
    workload_kind: 'Deployment',
    why: 'Deployment shop/checkout (labels namespace, deployment)',
    node: 'worker-1',
    node_via: 'pod',
    reporter: { namespace: 'ingress', pod: 'ingress-1', ready: true, restarts: 0 },
  },
  pods: { status: 'ok', data: { total: 2, pods: [problem, healthy] } },
  node: {
    status: 'ok',
    data: {
      node: {
        name: 'worker-1',
        conditions: [
          { type: 'Ready', status: 'True' },
          { type: 'MemoryPressure', status: 'True', reason: 'KubeletHasInsufficientMemory' },
        ],
      },
      not_ready_pods: 1,
      died_near_start: [
        {
          namespace: 'shop',
          pod: 'checkout-7d9f-x2',
          container: 'app',
          reason: 'OOMKilled',
          exit_code: 137,
          finished_at: '2026-12-18T14:47:00Z',
        },
      ],
    },
  },
  services: {
    status: 'ok',
    data: [{ namespace: 'shop', name: 'checkout', endpoints: { ready: 1, not_ready: 1, terminating: 0 } }],
  },
  events: {
    status: 'ok',
    data: [
      {
        object: 'Pod/checkout-7d9f-x2',
        type: 'Warning',
        reason: 'BackOff',
        message: 'Back-off restarting failed container',
        count: 12,
        last: '2026-12-18T14:48:00Z',
      },
      { object: '*', type: 'Normal', reason: 'Pulled', count: 40, last: '2026-12-18T14:48:00Z', noisy: true },
    ],
  },
  owner: {
    status: 'ok',
    data: {
      workload: {
        kind: 'Deployment',
        namespace: 'shop',
        name: 'checkout',
        generation: 5,
        observed_generation: 5,
        replicas: 2,
        ready_replicas: 1,
      },
      revisions: [
        {
          name: 'checkout-7d9f',
          revision: 5,
          created: '2026-12-18T14:40:00Z',
          images: ['registry.example.com/checkout:1.43'],
          replicas: 2,
        },
      ],
    },
  },
  logs: {
    status: 'ok',
    data: [
      {
        pod: 'checkout-7d9f-x2',
        container: 'app',
        previous: true,
        text: 'boot\n<script>alert(1)</script>\nout of memory',
        truncated: true,
      },
    ],
  },
  ...p,
});

const withDoc = (status: SnapshotStatus, d: Document = doc()): SnapshotResponse => ({
  status,
  queue_position: 0,
  snapshot: { id: 3, status, taken_at: taken, data: d },
});

async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

const calls = { get: 0, post: 0 };

// post answers a POST; by default it queues the snapshot again.
let post: () => Response;

// answers serves the snapshot with rs in turn, the last one again and
// again; a POST answers with post.
function answers(...rs: SnapshotResponse[]) {
  calls.get = 0;
  calls.post = 0;
  fetchStub({
    'GET /api/v1/alerts/7/snapshot': () => json(200, rs[Math.min(calls.get++, rs.length - 1)]),
    'POST /api/v1/alerts/7/snapshot': () => {
      calls.post++;
      return post();
    },
  });
}

type Labels = Record<string, string>;

// The labels of the alert the default document was taken for.
const ownLabels: Labels = { namespace: 'shop', deployment: 'checkout' };

// show renders the section of an alert with labels that started at startsAt
// (a minute before the snapshot by default) and returns what it reported to
// the card.
async function show(labels = ownLabels, startsAt = '2026-12-18T14:48:00Z') {
  const reported: unknown[] = [];
  const r = render(
    <SnapshotSection
      id={7}
      labels={labels}
      pod={own(labels, ['kube-state-metrics']).pod}
      startsAt={startsAt}
      onSnapshot={(s) => reported.push(s)}
    />,
  );
  await tick(0);
  return { reported, container: r.container };
}

beforeEach(async () => {
  await initI18n('en');
  post = () => json(202, { status: 'pending' });
  vi.useFakeTimers({
    now: new Date('2026-12-18T15:00:00Z'),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

// cells are the texts of the header and data cells of table, row by row.
const cells = (table: HTMLElement) =>
  within(table)
    .getAllByRole('row')
    .map((r) => [...r.querySelectorAll('th, td')].map((c) => c.textContent));

test('SnapshotSection waits in the queue, then shows the document', async () => {
  answers({ status: 'pending', queue_position: 3 }, withDoc('ok'));
  const { reported, container } = await show();
  expect(screen.getByText('Collecting, position 3 in queue')).toBeTruthy();
  expect(reported.at(-1)).toBe(undefined);

  await tick(5000);
  expect(reported.at(-1)).toEqual({
    id: 3,
    logs: doc().logs.data,
    pods: doc().pods.data,
    takenAt: '2026-12-18T14:49:00Z',
  });
  expect(screen.getByText('Taken at 14:49:00')).toBeTruthy();
  expect(
    screen.getByText(
      'Target: Deployment shop/checkout (by labels namespace and deployment) | node worker-1 (from pod)',
    ),
  ).toBeTruthy();
  expect(screen.getByText('exporter ingress/ingress-1, ready, restarts 0')).toBeTruthy();
  // The problem pods in a table, the healthy one by name.
  expect(cells(screen.getByRole('table', { name: 'Pods' }))).toEqual([
    ['Pod', 'Phase', 'Node', 'Container', 'State', 'Restarts', 'Last run', 'Limits'],
    [
      'checkout-7d9f-x2',
      'Running',
      'worker-1',
      'app',
      'waiting CrashLoopBackOff, not ready, back-off 5m0s restarting failed container',
      '4',
      'OOMKilled, exit 137, 14:47',
      'memory 512Mi',
    ],
  ]);
  expect(screen.getByRole('rowheader', { name: 'checkout-7d9f-x2' })).toBeTruthy();
  expect(screen.getByText('1 healthy: checkout-7d9f-q1')).toBeTruthy();
  // The bad condition first.
  const conditions = [...container.querySelectorAll('.conditions li')].map((li) => li.textContent);
  expect(conditions).toEqual(['MemoryPressure=True | KubeletHasInsufficientMemory', 'Ready=True']);
  expect(screen.getByText('1 pod not ready on the node')).toBeTruthy();
  expect(cells(screen.getByRole('table', { name: "Died near the alert's start" }))).toEqual([
    ['Pod', 'Container', 'Reason', 'Exit code', 'Time'],
    ['shop/checkout-7d9f-x2', 'app', 'OOMKilled', '137', '14:47'],
  ]);
  expect(screen.getByText('checkout: endpoints 1/2 ready')).toBeTruthy();
  const events = screen.getByRole('table', { name: 'Events' });
  expect(cells(events)).toEqual([
    ['Time', 'Type', 'Reason', 'Object', 'Count', 'Message'],
    ['14:48', 'Warning', 'BackOff', 'Pod/checkout-7d9f-x2', '12', 'Back-off restarting failed container'],
    ['14:48', 'Normal', 'Pulled (noisy)', '*', '40', ''],
  ]);
  // Data tables: column and row headers, the message wrapping by words.
  for (const table of screen.getAllByRole('table')) {
    expect(table.classList.contains('t')).toBe(true);
    expect(within(table).getAllByRole('columnheader').length).toBeGreaterThan(0);
    expect(within(table).getAllByRole('rowheader').length).toBeGreaterThan(0);
  }
  expect(within(events).getByText('Back-off restarting failed container').className).toBe('msg');
  // The owner line reads as one sentence; its values stand out like label
  // values do.
  const ownerLine = screen.getByText(
    (_, el) =>
      el?.tagName === 'P' &&
      el.textContent === 'Deployment checkout: ready 1 of 2 | revision #5 from 14:40, image checkout:1.43',
  );
  expect([...ownerLine.querySelectorAll('.label-value')].map((e) => e.textContent)).toEqual([
    'checkout',
    '1 of 2',
    '#5',
    'checkout:1.43',
  ]);
  expect(screen.getByText('checkout-7d9f-x2/app (previous run) | older lines cut')).toBeTruthy();
  // The log is text.
  expect(container.querySelector('script')).toBe(null);
  expect(container.querySelector('pre')?.textContent).toBe('boot\n<script>alert(1)</script>\nout of memory');
  expect(screen.queryByRole('button', { name: 'Retry snapshot' })).toBe(null);

  await tick(15_000);
  expect(calls.get).toBe(2);
});

// target shows a snapshot of t in Russian for an alert with labels, the
// owner as given.
async function target(t: TargetView, labels: Labels, owner: Document['owner'] = doc().owner) {
  await i18n.changeLanguage('ru');
  answers(withDoc('ok', doc({ target: t, owner })));
  await show(labels);
}

const podTarget = (name: string, why = `pod shop/${name} (labels namespace, pod)`): TargetView => ({
  kind: 'pod',
  namespace: 'shop',
  name,
  focus: name,
  why,
});

// A pod of several containers is a group of rows: one line under the group.
test('SnapshotSection puts each problem pod of the pods table in its own row group', async () => {
  const sidecar = { name: 'proxy', ready: true, restart_count: 0, state: 'running' };
  const two = { ...problem, containers: [...(problem.containers ?? []), sidecar] };
  const other = { ...problem, name: 'checkout-7d9f-x3' };
  answers(withDoc('ok', doc({ pods: { status: 'ok', data: { total: 2, pods: [two, other] } } })));
  await show();
  const groups = [...screen.getByRole('table', { name: 'Pods' }).querySelectorAll('tbody')];
  expect(groups.map((g) => [g.querySelector('th')?.textContent, g.rows.length])).toEqual([
    ['checkout-7d9f-x2', 2],
    ['checkout-7d9f-x3', 1],
  ]);
  expect(groups[0]?.querySelector('th')?.rowSpan).toBe(2);
});

// A pod list the API server cut at 500 has no true total.
test('SnapshotSection says there are more than 500 pods when the list was cut', async () => {
  answers(withDoc('ok', doc({ pods: { status: 'ok', data: { total: 500, more: true, pods: [problem] } } })));
  await show();
  expect(screen.getByText('more than 500 pods')).toBeTruthy();
  expect(screen.queryByText(/showing/)).toBe(null);
});

test('SnapshotSection names the target of the alert and the labels it came from', async () => {
  await target(podTarget('p1'), { namespace: 'shop', pod: 'p1' });
  expect(screen.getByText('Цель: под shop/p1 (по лейблам namespace и pod)')).toBeTruthy();
});

test('SnapshotSection takes the pod of a reported alert from exported_pod, as the planner does', async () => {
  // kube-state-metrics reports about checkout-1 from its own pod.
  const labels = { namespace: 'monitoring', pod: 'ksm-7c9f', exported_namespace: 'shop', exported_pod: 'checkout-1' };
  await target(podTarget('checkout-1', 'pod shop/checkout-1 (labels exported_namespace, exported_pod)'), labels);
  expect(screen.getByText('Цель: под shop/checkout-1 (по лейблам exported_namespace и exported_pod)')).toBeTruthy();
  expect(screen.queryByText(/Снимок общий/)).toBe(null);
});

test('SnapshotSection tells a snapshot shared with another pod of the owner', async () => {
  await target(podTarget('p2'), { namespace: 'shop', pod: 'p1' });
  expect(screen.getByText('Снимок общий для Deployment checkout: снят по поду shop/p2')).toBeTruthy();
});

// An alert about the Deployment itself has no pod of its own: the pod the
// snapshot looked at first is no other pod's.
test('SnapshotSection names the workload target of an alert without a pod', async () => {
  answers(withDoc('ok', doc({ target: { ...doc().target, focus: 'checkout-7d9f-x2' } })));
  await show();
  expect(screen.queryByText(/Snapshot shared/)).toBe(null);
  expect(screen.getByText(/^Target: Deployment shop\/checkout/)).toBeTruthy();
});

// The pod label of such an alert is the reporter of the metric.
test('SnapshotSection names the workload target of an alert with the pod of its reporter', async () => {
  answers(withDoc('ok', doc({ target: { ...doc().target, focus: 'checkout-7d9f-x2' } })));
  await show({ namespace: 'shop', deployment: 'checkout', pod: 'ksm-1', container: 'kube-state-metrics' });
  expect(screen.queryByText(/Snapshot shared/)).toBe(null);
});

test('SnapshotSection tells a workload snapshot shared with another pod of it', async () => {
  answers(withDoc('ok', doc({ target: { ...doc().target, focus: 'checkout-7d9f-x2' } })));
  await show({ namespace: 'shop', pod: 'checkout-7d9f-q1' });
  expect(screen.getByText(/^Snapshot shared by Deployment checkout: taken by pod shop\/checkout-7d9f-x2/)).toBeTruthy();
});

test('SnapshotSection tells a shared snapshot without its owner', async () => {
  await target(podTarget('p2'), { namespace: 'shop', pod: 'p1' }, { status: 'forbidden' });
  expect(screen.getByText('Снимок общий: снят по поду shop/p2')).toBeTruthy();
});

test('SnapshotSection names no labels the alert lacks', async () => {
  // Taken for an alert about the Deployment, shared with one about its pod.
  const workload: TargetView = {
    kind: 'workload',
    namespace: 'shop',
    name: 'checkout',
    workload_kind: 'Deployment',
    why: 'Deployment shop/checkout (labels namespace, deployment)',
  };
  await target(workload, { namespace: 'shop', pod: 'checkout-7d9f-x2' });
  expect(screen.getByText('Цель: Deployment shop/checkout')).toBeTruthy();
});

test.each<[string, TargetView, Labels, string]>([
  [
    'selector',
    { kind: 'selector', namespace: 'shop', why: 'pods app=checkout in shop (label app)' },
    { namespace: 'shop', app: 'checkout' },
    'Цель: поды app=checkout в shop (по лейблу app)',
  ],
  [
    'override',
    { kind: 'selector', namespace: 'shop', why: 'pods team=pay,tier=web in shop (override alertdesk_selector)' },
    { alertdesk_namespace: 'shop', alertdesk_selector: 'team=pay,tier=web' },
    'Цель: поды team=pay,tier=web в shop (по лейблу alertdesk_selector)',
  ],
  [
    'route',
    {
      kind: 'route',
      namespace: 'shop',
      name: 'web',
      workload_kind: 'HTTPRoute',
      route_rule: 0,
      why: 'HTTPRoute shop/web rule 0 (label route)',
    },
    { route: 'httproute/shop/web/rule/0' },
    'Цель: маршрут HTTPRoute shop/web, правило 0 (по лейблу route)',
  ],
  [
    'service',
    { kind: 'service', namespace: 'shop', name: 'checkout', why: 'service shop/checkout (labels namespace, service)' },
    { namespace: 'shop', service: 'checkout' },
    'Цель: сервис shop/checkout (по лейблам namespace и service)',
  ],
  [
    'namespace',
    { kind: 'namespace', namespace: 'shop', why: 'namespace shop (label namespace)' },
    { namespace: 'shop' },
    'Цель: namespace shop (по лейблу namespace)',
  ],
])('SnapshotSection words a %s target once', async (_, t, labels, want) => {
  await target(t, labels);
  expect(screen.getByText(want)).toBeTruthy();
});

test('SnapshotSection tells the owner in one line with its current revision', async () => {
  const d = doc();
  const owner = d.owner.data;
  if (!owner) throw new Error('no owner');
  const revision = (n: number, created: string) => ({
    name: `payments-${n}`,
    revision: n,
    created,
    images: [`registry.example.com/shop/payments:1.${n + 29}`],
    replicas: 1,
  });
  const o: OwnerView = {
    workload: { ...owner.workload, generation: 6 },
    revisions: [revision(14, '2026-12-18T14:05:00Z'), revision(13, '2026-12-18T12:00:00Z')],
  };
  await target(d.target, ownLabels, { status: 'ok', data: o });
  expect(
    screen.getByText(
      (_, el) =>
        el?.tagName === 'P' &&
        el.textContent ===
          'Deployment checkout: готово 1 из 2, раскатка не завершена | ревизия #14 от 14:05, образ payments:1.43',
    ),
  ).toBeTruthy();
  expect(screen.queryByText(/#13/)).toBe(null);
});

test('SnapshotSection says of no Job that its rollout is not finished', async () => {
  const job = { ...(doc().owner.data as OwnerView).workload, kind: 'Job', generation: 1, observed_generation: 0 };
  await target(podTarget('p1'), ownLabels, { status: 'ok', data: { workload: job } });
  const line = screen.getByText((_, el) => el?.tagName === 'P' && !!el.textContent?.startsWith('Job checkout: '));
  expect(line.textContent).toBe('Job checkout: готово 1 из 2');
});

test('SnapshotSection says that a log is empty', async () => {
  const log = { pod: 'checkout-7d9f-x2', container: 'app', text: ' \n' };
  answers(withDoc('ok', doc({ logs: { status: 'ok', data: [log] } })));
  const { container } = await show();
  expect(container.querySelector('figure')?.textContent).toBe('checkout-7d9f-x2/app (current)the log is empty');
  expect(container.querySelector('pre')).toBe(null);
});

test('SnapshotSection says which parts it could not get, in words', async () => {
  answers(
    withDoc(
      'partial',
      doc({
        pods: { status: 'error', error: 'no pods found' },
        events: { status: 'forbidden', error: 'events is forbidden' },
        services: { status: 'budget' },
        owner: { status: 'skipped' }, // not one for this target
      }),
    ),
  );
  await show();
  expect(screen.getByText('could not get pods: no pods found')).toBeTruthy();
  // An error it has no words for is kept for the title.
  expect(screen.getByText('could not get events: no permission').title).toBe('events is forbidden');
  expect(screen.getByText('could not get services: request budget exhausted')).toBeTruthy();
  expect(screen.queryByRole('heading', { name: 'Owner' })).toBe(null);
});

test('SnapshotSection shows what was read of a part that failed later, after the reason', async () => {
  const d = doc();
  answers(
    withDoc(
      'partial',
      doc({
        services: { status: 'forbidden', data: d.services.data },
        events: { status: 'error', error: 'kubernetes API unavailable', data: d.events.data },
        logs: { status: 'not_found', data: d.logs.data },
      }),
    ),
  );
  const { container } = await show();
  const text = container.textContent;
  for (const [reason, read] of [
    ['could not get services: no permission', 'checkout: '],
    ['could not get events', 'Back-off restarting failed container'],
    ['could not get logs: not found', 'out of memory'],
  ] as const) {
    expect(text).toContain(reason);
    expect(text.slice(text.indexOf(reason))).toContain(read);
  }
});

test('SnapshotSection tells when the snapshot was taken before offering to take it again', async () => {
  answers(withDoc('partial'));
  await show();
  const taken = screen.getByText('Taken at 14:49:00');
  const retry = screen.getByRole('button', { name: 'Retry snapshot' });
  expect(taken.compareDocumentPosition(retry) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
});

// A snapshot is taken per owner: one an earlier firing took is shown again.
test('SnapshotSection says a snapshot was taken before the alert started', async () => {
  answers({ status: 'ok', queue_position: 0, snapshot: { id: 3, status: 'ok', taken_at: '2026-12-18T14:22:32Z', data: doc() } });
  await show(ownLabels, '2026-12-18T14:30:00Z');
  expect(
    screen.getByText('Taken at 14:22:32, taken before this alert started, for an earlier one'),
  ).toBeTruthy();
});

test('SnapshotSection says nothing more of a snapshot taken after the alert started', async () => {
  answers(withDoc('ok'));
  await show(ownLabels, '2026-12-18T14:30:00Z');
  expect(screen.getByText('Taken at 14:49:00')).toBeTruthy();
});

test('SnapshotSection takes a partial snapshot again', async () => {
  answers(withDoc('partial'), { status: 'pending', queue_position: 0 }, withDoc('ok'));
  await show();
  fireEvent.click(screen.getByRole('button', { name: 'Retry snapshot' }));
  await tick(0);
  expect(calls).toEqual({ get: 2, post: 1 });
  expect(screen.getByText('Collecting, position 0 in queue')).toBeTruthy();

  await tick(5000);
  expect(calls.get).toBe(3);
  expect(screen.queryByRole('button', { name: 'Retry snapshot' })).toBe(null);
});

test('SnapshotSection says that the new snapshot failed and the one before is shown', async () => {
  const kept = 'The new snapshot failed, the previous one is shown';
  const again: SnapshotResponse = {
    status: 'partial',
    queue_position: 0,
    snapshot: { id: 4, status: 'partial', taken_at: '2026-12-18T15:00:00Z', data: doc() },
  };
  const pending: SnapshotResponse = { ...withDoc('partial'), status: 'pending' };
  answers(withDoc('partial'), pending, withDoc('partial'), pending, again);
  await show();
  expect(screen.queryByText(kept)).toBe(null);
  fireEvent.click(screen.getByRole('button', { name: 'Retry snapshot' }));
  await tick(0);
  expect(screen.queryByText(kept)).toBe(null); // queued
  await tick(5000);
  expect(screen.getByText(kept)).toBeTruthy();

  fireEvent.click(screen.getByRole('button', { name: 'Retry snapshot' }));
  await tick(0);
  expect(screen.queryByText(kept)).toBe(null);
  await tick(5000);
  expect([calls.get, screen.queryByText(kept)]).toEqual([5, null]); // another one, as partial
});

test('SnapshotSection says why no snapshot was taken', async () => {
  answers({ status: 'received_resolved', queue_position: 0 });
  await show();
  expect(screen.getByText('Not taken: the alert was already resolved when it arrived.')).toBeTruthy();
});

test('SnapshotSection reports the logs and the pods of the snapshot it shows', async () => {
  // Taken again: the old snapshot shows while the new one is queued.
  answers({ ...withDoc('partial'), status: 'pending' });
  const { reported } = await show();
  expect(reported.at(-1)).toEqual({
    id: 3,
    logs: doc().logs.data,
    pods: doc().pods.data,
    takenAt: '2026-12-18T14:49:00Z',
  });
});

// A part that failed may still carry data; the findings trust only one read whole.
test('SnapshotSection reports no pods of a pods part that is not ok', async () => {
  answers(withDoc('partial', doc({ pods: { status: 'error', error: 'timeout', data: doc().pods.data } })));
  const { reported } = await show();
  expect(reported.at(-1)).toEqual({ id: 3, logs: doc().logs.data, takenAt: '2026-12-18T14:49:00Z' });
});

test('SnapshotSection says why a skipped snapshot is empty', async () => {
  const skipped = { status: 'skipped' } as const;
  answers(
    withDoc(
      'skipped',
      doc({ pods: skipped, node: skipped, services: skipped, events: skipped, owner: skipped, logs: skipped }),
    ),
  );
  await show();
  expect(screen.getByText("Not taken: snapshots are off for this alert's target.")).toBeTruthy();
});

// A skipped snapshot stores a document without a target: only why it was
// not taken, in words, the raw reason in the title.
test('SnapshotSection says why a snapshot was skipped and nothing of its target', async () => {
  answers(
    withDoc('skipped', doc({ target: { kind: 'none', no_target: 'no Kubernetes access configured' } })),
  );
  const { container } = await show();
  const why = screen.getByText('Not taken: no Kubernetes access configured.');
  expect(why.title).toBe('no Kubernetes access configured');
  expect([...container.querySelectorAll('p')].map((p) => p.textContent)).toEqual([
    'Not taken: no Kubernetes access configured.',
  ]);
  expect(container.querySelectorAll('h3')).toHaveLength(0);
});

test('SnapshotSection tells only why it found no target', async () => {
  answers(withDoc('no_target', doc({ target: { kind: 'none', no_target: 'not found' } })));
  await show();
  expect(screen.getByText('target not found in the cluster')).toBeTruthy();
});

test('SnapshotSection keeps a reason it has no words for in the title', async () => {
  answers(
    withDoc('failed', doc({ target: { kind: 'none', no_target: 'resolving target: kubernetes API unavailable' } })),
  );
  await show();
  expect(screen.getByText('snapshot not taken').title).toBe('resolving target: kubernetes API unavailable');
});

const retry = () => screen.getByRole('button', { name: 'Retry snapshot' }) as HTMLButtonElement;

test.each(['failed', 'no_target'] as const)('SnapshotSection takes a %s snapshot again', async (status) => {
  answers(withDoc(status), { status: 'pending', queue_position: 0 });
  await show();
  fireEvent.click(retry());
  await tick(0);
  expect(calls).toEqual({ get: 2, post: 1 });
  expect(screen.getByText('Collecting, position 0 in queue')).toBeTruthy();
});

// Another try would find the same: the labels and the object do not change.
test.each([
  ['no target in labels', 0],
  ['instance is not a node', 0],
  ['workload selector uses matchExpressions', 0],
  ['service has no selector', 0],
  ['route rule has no service backends', 0],
  ['not found', 1],
  ['no pods found', 1],
  ['no access', 1],
  ['more than 20 pods in namespace', 1],
])('SnapshotSection offers another try after no target for the reason %s: %i', async (reason, want) => {
  answers(withDoc('no_target', doc({ target: { kind: 'none', no_target: reason } })));
  await show();
  expect(screen.queryAllByRole('button', { name: 'Retry snapshot' })).toHaveLength(want);
});

test('SnapshotSection only asks again when the snapshot is queued already', async () => {
  post = () => json(409, { error: 'snapshot already pending' });
  answers(withDoc('failed'), { status: 'pending', queue_position: 1 });
  await show();
  fireEvent.click(retry());
  await tick(0);
  expect(calls).toEqual({ get: 2, post: 1 });
  expect(screen.getByText('Collecting, position 1 in queue')).toBeTruthy();
  expect(screen.queryByText('Could not queue the snapshot')).toBe(null);
});

test('SnapshotSection says when it could not queue the snapshot', async () => {
  post = () => json(500, { error: 'internal error' });
  answers(withDoc('failed'));
  await show();
  fireEvent.click(retry());
  await tick(0);
  expect(calls.post).toBe(1);
  expect(screen.getByText('Could not queue the snapshot')).toBeTruthy();
  expect(retry().disabled).toBe(false);
});
