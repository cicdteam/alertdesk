// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import type uPlot from 'uplot';
import { beforeEach, expect, onTestFinished, test, vi } from 'vitest';
import type { PodsView, ResourcesResponse, ResourceWindow, Terminated } from '../api/types';
import { initI18n } from '../i18n';
import { fetchStub, json } from '../test/fetchStub';
import UPlotFake from '../test/uPlotFake';
import { Chart } from './Chart';
import { ResourcesSection } from './ResourcesSection';

vi.mock('uplot', () => import('../test/uPlotFake'));

const now = '2026-12-18T15:00:00Z';
const sec = (hhmm: string) => Date.parse(`2026-12-18T${hhmm}:00Z`) / 1000;
const mib = 1024 ** 2;

// win is two points, a minute apart, of one container.
const win = (start: string, p: Partial<ResourceWindow> = {}): ResourceWindow => ({
  start: sec(start),
  end: sec(start) + 60,
  step: 60,
  memory: [[256 * mib, 512 * mib]],
  cpu: [[0.25, 0.31]],
  throttling: [[0, 0.42]],
  ...p,
});

const resources = (p: Partial<ResourcesResponse> = {}): ResourcesResponse => ({
  status: 'ok',
  source: 'live',
  firing: { start: '2026-12-18T14:58:30Z' },
  lines: [{ pod: 'checkout-1', container: 'app' }],
  limits: [{ memory: 512 * mib, cpu: 1 }],
  total: 1,
  windows: [win('14:58')],
  ...p,
});

// two is resources of two containers of one pod.
const two = (limits: ResourcesResponse['limits']) =>
  resources({
    lines: [
      { pod: 'checkout-1', container: 'app' },
      { pod: 'checkout-1', container: 'proxy' },
    ],
    limits,
    total: 2,
    windows: [
      win('14:58', {
        memory: [[null, null], [10 * mib, 20 * mib]],
        cpu: [[0.1, 0.2], [0.3, 0.4]],
        throttling: [[0, 0], [0, 0]],
      }),
    ],
  });

async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

// show renders the section with rs as its answers, the last one again and
// again, and returns its container and the request counter.
async function show(rs: (ResourcesResponse | (() => Response))[], about: { pod?: string; waiting?: string; pods?: PodsView } = {}) {
  let calls = 0;
  fetchStub({
    'GET /api/v1/alerts/7/resources': () => {
      const r = rs[Math.min(calls++, rs.length - 1)];
      return typeof r === 'function' ? r() : json(200, r);
    },
  });
  const { container, rerender } = render(<ResourcesSection id={7} {...about} />);
  await tick(0);
  return { container, calls: () => calls, rerender };
}

// plain is s with its no-break spaces as spaces.
const plain = (s: string | null | undefined) => s?.replaceAll('\u00a0', ' ');

const captions = (container: HTMLElement) =>
  [...container.querySelectorAll('figcaption')].map((c) => plain([...c.children].map((s) => s.textContent).join(' ')));

const legend = (container: HTMLElement) =>
  [...container.querySelectorAll('.legend li')].map((li) => plain(li.textContent));

// ticks is how chart c labels v on its value axis.
const ticks = (c: UPlotFake | undefined, v: number) =>
  plain((c?.opts.axes?.[1]?.values as unknown as (u: unknown, splits: number[]) => string[])(c, [v])[0]);

// tip is the box under a cursor at point idx of chart c.
function tip(c: UPlotFake | undefined, idx: number) {
  const over = document.createElement('div');
  c?.opts.hooks?.setCursor?.forEach((h) => h?.({ over, cursor: { idx, left: 50, top: 20 } } as unknown as uPlot));
  return over.textContent;
}

// colorCharts gives the chart colors their own names as values.
function colorCharts() {
  const names = ['--fire', '--chart-1', '--chart-2', '--chart-3', '--chart-4', '--chart-5'];
  names.forEach((n) => document.documentElement.style.setProperty(n, n));
  onTestFinished(() => names.forEach((n) => document.documentElement.style.removeProperty(n)));
}

// dashed is the value and the color of the dashed line of c, if any.
function dashed(c: UPlotFake) {
  const i = c.opts.series.findIndex((s) => s.dash);
  return i < 0 ? undefined : [c.data[i]?.[0], c.opts.series[i]?.stroke];
}

const oom = (finished_at?: string): Terminated => ({ reason: 'OOMKilled', exit_code: 137, finished_at });

// died is a snapshot with the containers of pod checkout-1 that last ended so.
const died = (containers: Record<string, Terminated | undefined>, name = 'checkout-1'): PodsView => ({
  total: 1,
  pods: [
    {
      namespace: 'shop',
      name,
      problem: true,
      containers: Object.entries(containers).map(([name, last_terminated]) => ({
        name,
        ready: true,
        restart_count: 1,
        last_terminated,
      })),
    },
  ],
});

// marked is where c, a chart of the minute from start on that is 60 px wide,
// draws the dashed lines of its marks, in px, and in which color.
function marked(c: UPlotFake | undefined, start: string): [number, string][] {
  const at: [number, string][] = [];
  let dash: number[] = [];
  let x = 0;
  const ctx = {
    strokeStyle: '',
    save() {},
    restore() {},
    fillRect() {},
    beginPath() {},
    closePath() {},
    fill() {},
    lineTo() {},
    setLineDash: (d: number[]) => (dash = d),
    moveTo: (to: number) => (x = to),
    stroke: () => dash.length > 0 && at.push([x, ctx.strokeStyle]),
  };
  const u = { bbox: { left: 0, top: 0, width: 60, height: 100 }, valToPos: (v: number) => v - sec(start), ctx };
  c?.opts.hooks?.draw?.forEach((h) => h?.(u as unknown as uPlot));
  return at;
}

const jumps = () => screen.queryAllByText(/^Before the crash/).map((p) => plain(p.textContent));

beforeEach(async () => {
  await initI18n('en');
  UPlotFake.made = [];
  vi.useFakeTimers({
    now: new Date(now),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('ResourcesSection draws memory, CPU and throttling with the shared limit', async () => {
  const { container, calls } = await show([resources()]);
  const x = [sec('14:58'), sec('14:59')];
  expect(UPlotFake.made.map((c) => c.data)).toEqual([
    [x, [256, 512], [512, 512]],
    [x, [0.25, 0.31], [1, 1]],
    [x, [0, 0.42]],
  ]);
  expect(UPlotFake.made.map((c) => c.opts.height)).toEqual([120, 120, 120]);
  // Room for the plot and for more than one label of its value axis.
  expect(UPlotFake.made[0]?.opts.axes?.map((a) => [a.size, a.space])).toEqual([
    [30, undefined],
    [expect.any(Function), 20],
  ]);
  expect(UPlotFake.made[0]?.opts.series[2]?.dash).toEqual([6, 4]);
  expect(captions(container)).toEqual(['Memory 512 MiB of 512 MiB', 'CPU, cores 0.31 of 1', 'CPU throttling 42%']);
  expect(UPlotFake.made.map((c) => ticks(c, 0.5))).toEqual(['0.5 MiB', '0.5', '50%']);
  expect(legend(container)).toEqual(['checkout-1 / app', 'limit', 'firing time']);
  expect(screen.queryByRole('img')).toBe(null); // one line: the caption can be of no other
  expect(screen.getByText('14:58 - 14:59')).toBeTruthy();
  await tick(15_000);
  expect(calls()).toBe(1);
});

test('ResourcesSection tints the firing time on every chart', async () => {
  await show([resources()]);
  for (const { opts } of UPlotFake.made) {
    const rects: number[][] = [];
    const u = {
      bbox: { left: 0, top: 0, width: 60, height: 100 },
      valToPos: (v: number) => v - sec('14:58'),
      ctx: { save() {}, restore() {}, fillRect: (...r: number[]) => rects.push(r) },
    };
    opts.hooks?.draw?.forEach((h) => h?.(u as unknown as uPlot));
    expect(rects[0]).toEqual([30, 0, 30, 100]);
  }
});

// A number and its unit do not wrap apart.
test('ResourcesSection names the values under the cursor as its legend does', async () => {
  await show([two([{}, {}])]);
  expect(tip(UPlotFake.made[0], 1)).toBe('14:59:00 | checkout-1 / proxy 20\u00a0MiB');
  expect(tip(UPlotFake.made[1], 1)).toBe('14:59:00 | checkout-1 / app 0.2 | checkout-1 / proxy 0.4');
  cleanup();
  await show([resources({ limits: [{ memory: 2048 * mib }] })]);
  expect(tip(UPlotFake.made[3], 1)).toBe('14:59:00 | 0.5\u00a0GiB');
});

// uPlot draws no line for a value between two gaps and marks no points this
// dense: a container that lives for one sample would not be there.
test('ResourcesSection marks the values that have no line', async () => {
  colorCharts();
  const run = 487 * mib;
  const points = (row: (number | null)[]) => win('14:00', { end: sec('14:00') + 60 * (row.length - 1), memory: [row] });
  const cases: [(number | null)[], number[]][] = [
    [[null, run, null, run, null], [1, 3]],
    [[run, null, run, run, null, run], [0, 5]],
    [[run, run, null, run, run, run], []],
  ];
  for (const [row, marked] of cases) {
    await show([resources({ windows: [points(row)] })]);
    const marks = UPlotFake.made.at(-3)?.opts.series[1]?.points;
    // Filled as the line is drawn: uPlot fills them white otherwise.
    expect([row, marks]).toEqual([row, { filter: marked, fill: '--chart-3' }]);
    cleanup();
  }
});

test('Chart leaves the points, the scale and the names of other graphs to themselves', () => {
  const s = (pod: string) => ({ labels: { pod }, points: [[sec('14:58'), 5]] as [number, number][] });
  const w = { start: '2026-12-18T14:58:00Z', end: '2026-12-18T14:59:00Z', series: [s('a'), s('b')] };
  render(<Chart w={w} owned={1} />);
  const opts = UPlotFake.made[0]?.opts;
  expect([opts?.series[1]?.points, opts?.scales?.y]).toEqual([undefined, undefined]);
  expect(tip(UPlotFake.made[0], 0)).toBe('14:58:00 | pod="a" 5 | pod="b" 5');
});

test('ResourcesSection rounds the last values in its captions', async () => {
  const w = win('14:58', { memory: [[1, 510_700_000]], cpu: [[0.1, 0.2694]], throttling: [[0, 0.4237]] });
  const { container } = await show([resources({ windows: [w] })]);
  expect(captions(container)).toEqual(['Memory 487 MiB of 512 MiB', 'CPU, cores 0.269 of 1', 'CPU throttling 42.4%']);
});

// Usage against a limit is read as a share of the height.
test('ResourcesSection starts the scale of the values at 0', async () => {
  await show([resources({ windows: [win('14:58', { throttling: [[0, 0]] })] })]);
  expect(UPlotFake.made.map((c) => c.opts.scales?.y?.range)).toEqual([[0, null], [0, null], [0, 1]]);
});

// The same time stands under itself: the plots start at one x.
test('ResourcesSection gives the value axes of its charts the widest width', async () => {
  await show([resources({ windows: [win('02:00'), win('14:58')] })]);
  const size = (c: UPlotFake | undefined, labels: string[]) =>
    (c?.opts.axes?.[1]?.size as unknown as (u: unknown, labels: string[]) => number)(c, labels);
  const [memory, cpu, , , , last] = UPlotFake.made;
  expect(size(cpu, ['0', '1'])).toBe(50);
  expect(size(memory, ['0 MiB', '400 MiB'])).toBe(69);
  // Those already drawn are drawn again, now as wide.
  expect(UPlotFake.made.map((c) => c.redraws)).toEqual([0, 1, 1, 1, 1, 1]);
  expect([size(cpu, ['0', '1']), size(last, ['0%'])]).toEqual([69, 69]);
  expect(UPlotFake.made.map((c) => c.redraws)).toEqual([0, 1, 1, 1, 1, 1]);

  // A new theme draws new charts: those before are gone.
  document.documentElement.dataset.theme = 'dark';
  await tick(0);
  expect(size(UPlotFake.made[6], ['1,000 MiB'])).toBe(83);
  expect(UPlotFake.made.map((c) => c.redraws)).toEqual([0, 1, 1, 1, 1, 1, 0, 1, 1, 1, 1, 1]);
});

test('ResourcesSection draws GiB from 1024 MiB on', async () => {
  const { container } = await show([resources({ limits: [{ memory: 2048 * mib }] })]);
  expect(UPlotFake.made[0]?.data.slice(1)).toEqual([[0.25, 0.5], [2, 2]]);
  expect(captions(container)[0]).toBe('Memory 512 MiB of 2 GiB');
});

test('ResourcesSection draws GiB for a large value without a limit', async () => {
  const { container } = await show([
    resources({ limits: [{}], windows: [win('14:58', { memory: [[1024 * mib, 512 * mib]] })] }),
  ]);
  expect(UPlotFake.made[0]?.data.slice(1)).toEqual([[1, 0.5]]);
  expect(captions(container)[0]).toBe('Memory 512 MiB');
  expect(legend(container)).toEqual(['checkout-1 / app', 'firing time']);
});

// The sidecar takes the chart to GiB: the caption of the app does not follow.
test('ResourcesSection tells a value and its limit each in the unit it reads well in', async () => {
  const cases: [value: number, limit: number, caption: string][] = [
    [505, 512, 'Memory 505 MiB of 512 MiB'],
    [20, 1024, 'Memory 20 MiB of 1 GiB'],
    [1536, 2048, 'Memory 1.5 GiB of 2 GiB'],
    // Killed above its limit.
    [1024, 512, 'Memory 1 GiB of 512 MiB'],
  ];
  for (const [v, limit, caption] of cases) {
    const { container } = await show([
      {
        ...two([{ memory: limit * mib }, { memory: 2048 * mib }]),
        windows: [win('14:58', { memory: [[v * mib, v * mib], [1024 * mib, 1024 * mib]], cpu: [[1, 1], [1, 1]] })],
      },
    ]);
    expect(captions(container)[0]).toBe(caption);
    const memory = UPlotFake.made.at(-3);
    expect([ticks(memory, 0.5), memory?.data[3]]).toEqual(['0.5 GiB', [limit / 1024, limit / 1024]]);
    cleanup();
  }
});

// Each window draws the limit of the line its caption is of.
test('ResourcesSection draws the limits of both lines when the windows are of different ones', async () => {
  colorCharts();
  const r = two([{ memory: 512 * mib }, { memory: 128 * mib }]);
  const cpu = [[1, 1], [1, 1]];
  const { container } = await show([
    {
      ...r,
      windows: [
        win('02:00', { memory: [[mib, mib], [mib, mib]], cpu, throttling: cpu }),
        win('14:58', { memory: [[null, null], [mib, mib]], cpu, throttling: cpu }),
      ],
    },
  ]);
  expect([UPlotFake.made[0], UPlotFake.made[3]].map((c) => c && dashed(c))).toEqual([
    [512, '--chart-3'],
    [128, '--chart-5'],
  ]);
  expect(legend(container).slice(2)).toEqual([
    'limit: checkout-1 / app',
    'limit: checkout-1 / proxy',
    'firing time',
  ]);
});

test('ResourcesSection draws the own limit of the captioned line when limits differ', async () => {
  colorCharts();
  const { container } = await show([
    two([
      { memory: 512 * mib, cpu: 0.5 },
      { memory: 1024 * mib, cpu: 2 },
    ]),
  ]);
  expect(UPlotFake.made.map(dashed)).toEqual([[1, '--chart-5'], [0.5, '--chart-3'], undefined]);
  // Each caption is of the first line with a value, against its own limit.
  expect(captions(container).slice(0, 2)).toEqual(['Memory 20 MiB of 1 GiB', 'CPU, cores 0.2 of 0.5']);
  const swatches = screen.getAllByRole<HTMLElement>('img');
  expect(swatches.map((s) => [s.getAttribute('aria-label'), s.style.borderColor])).toEqual([
    ['checkout-1 / proxy', 'var(--chart-5)'],
    ['checkout-1 / app', 'var(--chart-3)'],
    ['checkout-1 / app', 'var(--chart-3)'],
  ]);
  expect(legend(container)).toEqual([
    'checkout-1 / app, limits: 512 MiB, CPU 0.5',
    'checkout-1 / proxy, limits: 1 GiB, CPU 2',
    'limit: checkout-1 / app',
    'limit: checkout-1 / proxy',
    'firing time',
  ]);
  const marks = [...container.querySelectorAll<HTMLElement>('.swatch.threshold')];
  expect(marks.map((s) => s.style.borderColor)).toEqual(['var(--chart-3)', 'var(--chart-5)']);
});

test('ResourcesSection shares no limit that a container lacks', async () => {
  colorCharts();
  const { container } = await show([two([{ memory: 512 * mib, cpu: 1 }, { cpu: 1 }])]);
  expect(UPlotFake.made.map(dashed)).toEqual([undefined, [1, '--fire'], undefined]);
  // The memory is that of the proxy, which has no limit.
  expect(captions(container)[0]).toBe('Memory 20 MiB');
  expect(legend(container)).toEqual([
    'checkout-1 / app, limits: 512 MiB',
    'checkout-1 / proxy',
    'limit',
    'firing time',
  ]);
});

test('ResourcesSection leaves throttling out without a CPU limit', async () => {
  const { container } = await show([resources({ windows: [win('14:58', { throttling: [[null, null]] })] })]);
  expect(UPlotFake.made).toHaveLength(2);
  expect(captions(container)).toHaveLength(2);
});

// A killed container has no values until it runs again.
test('ResourcesSection keeps the gap where a container has no values', async () => {
  await show([resources({ windows: [win('14:57', { end: sec('14:59'), memory: [[256 * mib, null, 128 * mib]] })] })]);
  expect(UPlotFake.made[0]?.data).toEqual([
    [sec('14:57'), sec('14:58'), sec('14:59')],
    [256, null, 128],
    [512, 512, 512],
  ]);
});

test('ResourcesSection says which chart failed', async () => {
  const { container } = await show([
    resources({ failed: ['cpu'], windows: [win('14:58', { cpu: [[null, null]] })] }),
  ]);
  expect(UPlotFake.made).toHaveLength(2);
  expect(captions(container)).toEqual(['Memory 512 MiB of 512 MiB', 'CPU, cores', 'CPU throttling 42%']);
  const said = screen.getAllByText('Could not get the metrics');
  expect(said).toHaveLength(1);
  expect(said[0]?.closest('figure')?.querySelector('figcaption')?.textContent).toBe('CPU, cores');
});

test('ResourcesSection says that throttling failed rather than leaving it out', async () => {
  await show([resources({ failed: ['throttling'], windows: [win('14:58', { throttling: [[null, null]] })] })]);
  expect(UPlotFake.made).toHaveLength(2);
  expect(screen.getByText('Could not get the metrics')).toBeTruthy();
});

test('ResourcesSection waits for the snapshot', async () => {
  const { calls } = await show([{ status: 'pending' }, resources()]);
  expect(screen.getByText('Waiting for the snapshot')).toBeTruthy();
  expect(UPlotFake.made).toHaveLength(0);
  await tick(5000);
  expect(screen.queryByText('Waiting for the snapshot')).toBe(null);
  expect([calls(), UPlotFake.made.length]).toEqual([2, 3]);
});

test('ResourcesSection says why there are no metrics', async () => {
  const none = resources({ status: 'no_data', lines: [], limits: undefined, total: 0 });
  const { container } = await show([none], { waiting: 'ImagePullBackOff' });
  expect(screen.getByText('No metrics: the container did not start (ImagePullBackOff)')).toBeTruthy();
  expect(container.querySelector('figure, .legend')).toBe(null);
  await show([none]);
  expect(screen.getByText('No metrics for this time')).toBeTruthy();
});

test("ResourcesSection says that the alert's own pod has no metrics", async () => {
  const none = resources({ status: 'no_data', lines: [], limits: undefined, total: 1 });
  await show([none], { pod: 'checkout-1', waiting: 'ImagePullBackOff' });
  expect(screen.getByText('No metrics of checkout-1: the container did not start (ImagePullBackOff)')).toBeTruthy();
  cleanup();
  await show([none], { pod: 'checkout-1' });
  expect(screen.getByText('No metrics of checkout-1 for this time')).toBeTruthy();
  cleanup();
  await initI18n('ru');
  await show([none], { pod: 'checkout-1' });
  expect(screen.getByText('Метрик checkout-1 за это время нет')).toBeTruthy();
});

// A pod alert gets the lines of its pod alone: there is nothing to say above them.
test('ResourcesSection says nothing above the charts', async () => {
  const { container } = await show([resources()], { pod: 'checkout-2', waiting: 'ImagePullBackOff' });
  expect(container.querySelector('section > p')).toBe(null);
  expect(screen.queryByRole('img')).toBe(null);
});

test('ResourcesSection tells up to when stored charts go when the TSDB is of no use', async () => {
  const stored = resources({ source: 'stored', until: '2026-12-18T14:20:00Z', reason: 'tsdb: connection refused' });
  const { container } = await show([stored]);
  const note = screen.getByText('Stored charts, data until 14:20');
  // The raw reason is for the title alone.
  expect(note.title).toBe('tsdb: connection refused');
  expect(note.nextElementSibling).toBe(container.querySelector('.chart-windows'));
  expect(UPlotFake.made).toHaveLength(3);
  cleanup();
  await initI18n('ru');
  await show([stored]);
  expect(screen.getByText('Сохранённые графики, данные до 14:20')).toBeTruthy();
});

// Complete stored charts lack nothing.
test('ResourcesSection says nothing of stored charts without a reason', async () => {
  const { container } = await show([resources({ source: 'stored', until: '2026-12-18T14:59:00Z' })]);
  expect(container.querySelector('section > p')).toBe(null);
  expect(UPlotFake.made).toHaveLength(3);
});

test('ResourcesSection is not there without pods', async () => {
  for (const status of ['no_target', 'not_configured'] as const) {
    const { container, calls } = await show([{ status }]);
    await tick(15_000);
    expect([status, container.innerHTML, calls()]).toEqual([status, '', 1]);
  }
});

test('ResourcesSection is not there before the first answer', async () => {
  fetchStub({ 'GET /api/v1/alerts/7/resources': () => new Promise<Response>(() => undefined) });
  const { container } = render(<ResourcesSection id={7} />);
  await tick(0);
  expect(container.innerHTML).toBe('');
});

test('ResourcesSection offers a retry after an error', async () => {
  const { calls } = await show([{ status: 'error', reason: 'tsdb: connection refused' }, resources()]);
  // The raw reason is for the title alone.
  expect(screen.getByText('Could not get the metrics').title).toBe('tsdb: connection refused');
  await tick(15_000);
  expect(calls()).toBe(1);
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect([calls(), UPlotFake.made.length]).toEqual([2, 3]);
  expect(screen.queryByText('Could not get the metrics')).toBe(null);
});

test('ResourcesSection offers a retry when its request fails, after a pending answer too', async () => {
  const fail = () => json(500, { error: 'internal error' });
  const { calls } = await show([fail, { status: 'pending' }, fail, resources()]);
  expect(screen.getByText('Could not get the metrics')).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect(screen.getByText('Waiting for the snapshot')).toBeTruthy();
  await tick(5000);
  expect(screen.getByText('Could not get the metrics')).toBeTruthy();
  expect(screen.queryByText('Waiting for the snapshot')).toBe(null);
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect([calls(), UPlotFake.made.length]).toEqual([4, 3]);
});

test('ResourcesSection tells the cut', async () => {
  const lines = [1, 2, 3, 4, 5].map((n) => ({ pod: `checkout-${n}`, container: 'app' }));
  const five = <T,>(row: T) => lines.map(() => row);
  const p = {
    lines,
    limits: five({ memory: 512 * mib }),
    windows: [win('14:58', { memory: five([mib, mib]), cpu: five([1, 1]), throttling: five([null, null]) })],
  };
  await show([resources({ ...p, total: 7 })]);
  expect(screen.getByText('showing 5 of 7 series')).toBeTruthy();
});

// Not to be taken for the graph of the rule above, whose first line is blue.
test('ResourcesSection has its own order of the line colors', async () => {
  colorCharts();
  const lines = [1, 2, 3, 4, 5].map((n) => ({ pod: `checkout-${n}`, container: 'app' }));
  const five = lines.map(() => [1, 1]);
  const { container } = await show([
    resources({ lines, limits: undefined, total: 5, windows: [win('14:58', { memory: five, cpu: five, throttling: five })] }),
  ]);
  const order = ['--chart-3', '--chart-5', '--chart-4', '--chart-2', '--chart-1'];
  expect(UPlotFake.made.map((c) => c.opts.series.slice(1).map((s) => s.stroke))).toEqual([order, order, order]);
  const swatches = [...container.querySelectorAll<HTMLElement>('.legend .swatch')].slice(0, 5);
  expect(swatches.map((s) => s.style.borderColor)).toEqual(order.map((c) => `var(${c})`));
});

// total counts a container without data too: that is no cut.
test('ResourcesSection tells no cut of a container that has no data', async () => {
  await show([resources({ total: 2 })]);
  expect(screen.queryByText(/^showing/)).toBe(null);
});

test('ResourcesSection draws both windows of a long alert', async () => {
  const { container } = await show([
    resources({ windows: [win('02:00', { memory: [[null, null]] }), win('14:58', { throttling: [[null, null]] })] }),
  ]);
  // One legend; a chart that only the other window has says so.
  expect(captions(container)).toEqual([
    'Memory',
    'CPU, cores 0.31 of 1',
    'CPU throttling 42%',
    'Memory 512 MiB of 512 MiB',
    'CPU, cores 0.31 of 1',
    'CPU throttling',
  ]);
  expect(screen.getAllByText('No metrics for this time')).toHaveLength(2);
  expect(UPlotFake.made).toHaveLength(4);
  expect(container.querySelectorAll('.legend')).toHaveLength(1);
  expect(screen.getByText('Start: 02:00 - 02:01')).toBeTruthy();
  expect(screen.getByText('Last hour: 14:58 - 14:59 (12h 57m skipped)')).toBeTruthy();
});

test('ResourcesSection draws six charts when both windows have it all', async () => {
  await show([resources({ windows: [win('02:00'), win('14:58')] })]);
  expect(UPlotFake.made).toHaveLength(6);
});

// Killed between two samples: no metric shows that the limit was reached.
test('ResourcesSection marks when its container died and tells of a jump the samples may lack', async () => {
  document.documentElement.style.setProperty('--fg', 'ink');
  onTestFinished(() => void document.documentElement.style.removeProperty('--fg'));
  const r = resources({
    limits: [{ memory: 700 * mib, cpu: 1 }],
    windows: [win('14:58', { memory: [[395 * mib, 164 * mib]] })],
  });
  const pods = died({ app: oom('2026-12-18T14:58:20Z') });
  const { container } = await show([r], { pods });
  expect(UPlotFake.made.map((c) => marked(c, '14:58'))).toEqual([[[20, 'ink']], [[20, 'ink']], [[20, 'ink']]]);
  // A mark is no series: neither the scale nor the box under the cursor know it.
  expect(UPlotFake.made[0]?.data).toHaveLength(3);
  expect(legend(container)).toEqual(['checkout-1 / app', 'limit', 'OOMKilled 14:58:20', 'firing time']);
  expect(jumps()).toEqual([
    'Before the crash 395 MiB of 700 MiB: a jump may have been shorter than the interval between samples',
  ]);
  expect(container.querySelector('.legend')?.nextElementSibling?.textContent).toMatch(/^Before the crash/);
  cleanup();
  await initI18n('ru');
  await show([r], { pods });
  expect(plain(screen.getByText(/^Перед падением/).textContent)).toBe(
    'Перед падением 395 МиБ из 700 МиБ: скачок мог быть короче интервала замеров',
  );
});

test('ResourcesSection says which of its containers died', async () => {
  const r = two([{ memory: 512 * mib }, { memory: 512 * mib }]);
  const pods = died({
    app: { exit_code: 2, finished_at: '2026-12-18T14:58:40Z' },
    proxy: oom('2026-12-18T14:58:10Z'),
  });
  const { container } = await show([r], { pods });
  expect(marked(UPlotFake.made[0], '14:58').map(([x]) => x)).toEqual([10, 40]);
  expect(legend(container).slice(3, 5)).toEqual([
    'OOMKilled 14:58:10, checkout-1 / proxy',
    'exit 2 14:58:40, checkout-1 / app',
  ]);
  expect(jumps()).toEqual([
    'Before the crash of checkout-1 / proxy: 10 MiB of 512 MiB, a jump may have been shorter than the interval between samples',
  ]);
});

test('ResourcesSection marks no death that it does not know or show, nor a success', async () => {
  const at = '2026-12-18T14:58:20Z';
  const cases: [string, PodsView | undefined][] = [
    ['no snapshot', undefined],
    ['another pod', died({ app: oom(at) }, 'checkout-2')],
    ['another container', died({ proxy: oom(at) })],
    ['never died', died({ app: undefined })],
    ['no time', died({ app: oom() })],
    ['before the window', died({ app: oom('2026-12-18T14:57:59Z') })],
    ['after the window', died({ app: oom('2026-12-18T14:59:01Z') })],
    ['completed', died({ app: { reason: 'Completed', exit_code: 1, finished_at: at } })],
    ['exit 0 without a reason', died({ app: { exit_code: 0, finished_at: at } })],
  ];
  for (const [name, pods] of cases) {
    const { container } = await show([resources({ limits: [{ memory: 700 * mib }] })], { pods });
    expect([name, marked(UPlotFake.made.at(-3), '14:58'), legend(container), jumps()]).toEqual([
      name,
      [],
      ['checkout-1 / app', 'limit', 'firing time'],
      [],
    ]);
    cleanup();
  }
});

// The kernel may kill a child process alone: the container then exits with 0.
test('ResourcesSection marks an OOM kill whatever the exit code', async () => {
  const { container } = await show([resources()], { pods: died({ app: { ...oom('2026-12-18T14:58:20Z'), exit_code: 0 } }) });
  expect(marked(UPlotFake.made[0], '14:58')).toHaveLength(1);
  expect(legend(container)).toContain('OOMKilled 14:58:20');
});

test('ResourcesSection marks a death at either end of its window', async () => {
  for (const [at, x] of [['14:58:00', 0], ['14:59:00', 60]] as const) {
    const { container } = await show([resources()], { pods: died({ app: oom(`2026-12-18T${at}Z`) }) });
    expect(marked(UPlotFake.made.at(-3), '14:58').map(([left]) => left)).toEqual([x]);
    expect(legend(container)).toContain(`OOMKilled ${at}`);
    cleanup();
  }
});

test('ResourcesSection tells of a jump only by a fresh value well under the limit', async () => {
  const at = '2026-12-18T14:58:00Z';
  const row = (...mibs: (number | null)[]) =>
    win('14:52', { end: sec('14:59'), memory: [mibs.map((v) => v && v * mib)] });
  const run = (started_at: string) => ({ ...oom(at), started_at });
  const before = row(null, null, null, null, null, 50, null, 10);
  const under = row(null, null, null, null, null, 89, 90, 10); // 90 is at the death itself
  const cases: [name: string, w: ResourceWindow, limit: number | undefined, d: Terminated, told: string[]][] = [
    ['at 90%', under, 100, oom(at), []],
    ['under 90%', under, 101, oom(at), ['90 MiB of 101 MiB']],
    ['no limit', under, undefined, oom(at), []],
    ['another reason', under, 700, { ...oom(at), reason: 'Error' }, []],
    ['5 min old', row(null, 50, null, null, null, null, null, 10), 100, oom(at), ['50 MiB of 100 MiB']],
    ['6 min old', row(50, null, null, null, null, null, null, 10), 100, oom(at), []],
    // The last sample before the death may be drawn only at the first point after it.
    ['90% right after', row(null, null, null, null, null, 40, 50, 90), 100, oom(at), []],
    ['under 90% right after', row(null, null, null, null, null, 40, 50, 89), 100, oom(at), ['50 MiB of 100 MiB']],
    ['of the run before', before, 100, run('2026-12-18T14:57:01Z'), []],
    ['of the run that died', before, 100, run('2026-12-18T14:57:00Z'), ['50 MiB of 100 MiB']],
    ['an unknown start', before, 100, run(''), ['50 MiB of 100 MiB']],
    ['none before', row(null, null, null, null, null, null, null, 10), 100, oom(at), []],
  ];
  for (const [name, w, limit, d, told] of cases) {
    const memory = limit && limit * mib;
    const { container } = await show([resources({ limits: [{ memory }], windows: [w] })], { pods: died({ app: d }) });
    const said = jumps().map((s) => /crash (.*):/.exec(s ?? '')?.[1]);
    // The mark is there all the same.
    expect([name, said, legend(container).some((l) => l?.endsWith('14:58:00'))]).toEqual([name, told, true]);
    cleanup();
  }
});

test('ResourcesSection marks a death in the window it falls into', async () => {
  const r = resources({ limits: [{ memory: 700 * mib }], windows: [win('02:00'), win('14:58')] });
  const { container } = await show([r], { pods: died({ app: oom('2026-12-18T14:58:20Z') }) });
  expect([marked(UPlotFake.made[0], '02:00'), marked(UPlotFake.made[3], '14:58')].map((m) => m.length)).toEqual([0, 1]);
  // Once for the section, whichever window it is of.
  expect(jumps()).toHaveLength(1);
  expect(container.querySelector('.chart-windows')?.textContent).not.toMatch(/Before the crash/);
});

// While a snapshot is taken again the stored one comes anew with each poll.
test('ResourcesSection draws its charts again only for another death', async () => {
  const at = (s: string) => died({ app: oom(`2026-12-18T14:58:${s}Z`) });
  const { rerender } = await show([resources()], { pods: at('20') });
  rerender(<ResourcesSection id={7} pods={at('20')} />);
  expect(UPlotFake.made).toHaveLength(3);
  rerender(<ResourcesSection id={7} pods={at('40')} />);
  expect(UPlotFake.made).toHaveLength(6);
  expect(marked(UPlotFake.made[3], '14:58').map(([x]) => x)).toEqual([40]);
});

test('ResourcesSection speaks Russian, its numbers too', async () => {
  await initI18n('ru');
  const { container } = await show([resources({ windows: [win('14:58', { memory: [[0, 0.5 * mib]] })] })]);
  expect(screen.getByRole('heading', { name: 'Ресурсы подов' })).toBeTruthy();
  expect(captions(container)).toEqual([
    'Память 0,5 МиБ из 512 МиБ',
    'CPU, ядра 0,31 из 1',
    'Throttling CPU 42 %',
  ]);
});
