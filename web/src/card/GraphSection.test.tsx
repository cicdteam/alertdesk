// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import type uPlot from 'uplot';
import { beforeEach, expect, onTestFinished, test, vi } from 'vitest';
import type { GraphResponse, Series, WindowData } from '../api/types';
import { initI18n } from '../i18n';
import { fetchStub, json } from '../test/fetchStub';
import UPlotFake from '../test/uPlotFake';
import { GraphSection } from './GraphSection';

vi.mock('uplot', () => import('../test/uPlotFake'));

const now = '2026-12-18T15:00:00Z';
const sec = (hhmm: string) => Date.parse(`2026-12-18T${hhmm}:00Z`) / 1000;

const labels = { alertname: 'HighErrorRate', namespace: 'shop', pod: 'checkout-2', severity: 'critical' };

// The server sorts the series by their labels: the alert's own comes second.
const other: Series = { labels: { namespace: 'shop', pod: 'checkout-1' }, points: [[sec('14:50'), 0.1], [sec('14:51'), 0.2]] };
const own: Series = { labels: { namespace: 'shop', pod: 'checkout-2' }, points: [[sec('14:50'), 0.6], [sec('14:50') + 30, 0.9]] };

const win = (start: string, end: string, series: Series[], total = series.length): WindowData => ({
  start: `2026-12-18T${start}:00Z`,
  end: `2026-12-18T${end}:00Z`,
  step: 30e9,
  series,
  total,
});

const graph = (windows: WindowData[]): GraphResponse => ({
  status: 'ok',
  source: 'live',
  rule: {
    group: 'shop',
    name: 'HighErrorRate',
    expr: 'rate(http_errors_total[5m]) > 0.5',
    for: 300e9,
    labels: null,
    annotations: null,
    match_by: 'labels',
    series_labels: { namespace: 'shop' },
  },
  firing: { start: '2026-12-18T14:48:00Z' },
  graph: {
    query: '(rate(http_errors_total[5m])) and on(namespace) label_replace(vector(1), "namespace", "shop", "", "")',
    op: '>',
    threshold: 0.5,
    windows,
    taken_at: now,
  },
});

async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

// answers serves the graph with rs in turn, the last one again and again,
// and returns the request counter.
function answers(...rs: GraphResponse[]): () => number {
  let calls = 0;
  fetchStub({
    'GET /api/v1/alerts/7/graph': () => json(200, rs[Math.min(calls++, rs.length - 1)]),
  });
  return () => calls;
}

// show renders the section and returns the value lines it reported.
async function show() {
  const lines: (string | undefined)[] = [];
  const r = render(<GraphSection id={7} labels={labels} onValueLine={(l) => lines.push(l)} />);
  await tick(0);
  return { lines, container: r.container };
}

// firingRects is what a chart of 14:18 - 15:00 fills over its plot, 10 px a
// minute.
function firingRects(opts?: uPlot.Options): number[][] {
  const rects: number[][] = [];
  const u = {
    bbox: { left: 0, top: 20, width: 420, height: 100 },
    valToPos: (v: number) => (v - sec('14:18')) / 6,
    ctx: { save() {}, restore() {}, fillRect: (...r: number[]) => rects.push(r) },
  };
  opts?.hooks?.draw?.forEach((h) => h?.(u as unknown as uPlot));
  return rects;
}

beforeEach(async () => {
  await initI18n('en');
  UPlotFake.made = [];
  vi.useFakeTimers({
    now: new Date(now),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('GraphSection draws a chart per window once the graph is collected', async () => {
  const calls = answers({ status: 'pending' }, graph([win('12:00', '13:00', [other, own]), win('14:18', '15:00', [other, own])]));
  const { lines } = await show();
  expect(screen.getByText('Collecting the graph')).toBeTruthy();
  expect(UPlotFake.made).toHaveLength(0);

  await tick(5000);
  expect(UPlotFake.made).toHaveLength(2);
  const opts = UPlotFake.made[1]?.opts;
  expect(opts?.series.map((s) => s.label)).toEqual([
    undefined,
    'namespace="shop", pod="checkout-2"',
    'namespace="shop", pod="checkout-1"',
    '>',
  ]);
  // As wide as the alert's own line, to be seen where both are the same: "== 0".
  expect(opts?.series.slice(1).map((s) => [s.width, s.dash])).toEqual([[2, undefined], [1, undefined], [2, [6, 4]]]);
  const x = [sec('14:50'), sec('14:50') + 30, sec('14:51')];
  expect(UPlotFake.made[1]?.data).toEqual([x, [0.6, 0.9, null], [0.1, null, 0.2], [0.5, 0.5, 0.5]]);
  expect(lines.at(-1)).toBe('0.9 > 0.5 at 14:50, rising');
  expect(screen.getAllByText('namespace="shop", pod="checkout-2"')).toHaveLength(2); // the legends
  expect(screen.getByText('rate(http_errors_total[5m]) > 0.5')).toBeTruthy();

  // The firing interval, 14:48 to now, on the plot of 14:18 - 15:00: a tint
  // of the whole height and a line at its start.
  expect(firingRects(opts)).toEqual([
    [300, 20, 120, 100],
    [300, 20, 1, 100],
  ]);

  await tick(15_000);
  expect(calls()).toBe(2);
});

test('GraphSection marks the end of a firing too, and no edge outside of the plot', async () => {
  const g = graph([win('14:18', '15:00', [own])]);
  answers({ ...g, firing: { start: '2026-12-18T14:48:00Z', end: '2026-12-18T14:58:00Z' } });
  await show();
  expect(firingRects(UPlotFake.made[0]?.opts)).toEqual([
    [300, 20, 100, 100],
    [300, 20, 1, 100],
    [399, 20, 1, 100],
  ]);
  cleanup();
  answers({ ...g, firing: { start: '2026-12-18T10:00:00Z' } });
  await show();
  expect(firingRects(UPlotFake.made[1]?.opts)).toEqual([[0, 20, 420, 100]]);
});

// The side of the threshold where the condition holds is filled: up to the
// top of the scale, down to its bottom, none for an equality.
test('GraphSection tints the side of the threshold that fires', async () => {
  const u = { scales: { y: { min: -1, max: 9 } } } as unknown as uPlot;
  const cases: [string, number | undefined][] = [
    ['>', 9],
    ['>=', 9],
    ['<', -1],
    ['<=', -1],
    ['==', undefined],
    ['!=', undefined],
  ];
  for (const [op, to] of cases) {
    const g = graph([win('14:18', '15:00', [own])]);
    answers({ ...g, graph: g.graph && { ...g.graph, op } });
    const { container } = await show();
    const s = UPlotFake.made.at(-1)?.opts.series[2];
    const fillTo = s?.fillTo as ((u: uPlot) => number) | undefined;
    expect([op, fillTo?.(u), Boolean(s?.fill)]).toEqual([op, to, to !== undefined]);
    expect([op, container.querySelector('.swatch.threshold')?.closest('li')?.textContent]).toEqual([
      op,
      to === undefined ? `${op} 0.5` : `${op} 0.5 (tinted - the condition holds)`,
    ]);
    cleanup();
  }
});

// uPlot would give a scale of 0 - 100 to nothing but zeros, as of "up == 0".
test('GraphSection gives zeros a scale of 0 - 1', async () => {
  const zeros: Series = { labels: { pod: 'checkout-2' }, points: [[sec('14:50'), 0], [sec('14:51'), 0]] };
  const g = graph([win('14:18', '15:00', [zeros])]);
  answers({ ...g, graph: g.graph && { ...g.graph, op: '==', threshold: 0 } });
  await show();
  expect(UPlotFake.made[0]?.opts.scales?.y?.range).toEqual([0, 1]);
  cleanup();
  answers({ ...g, graph: g.graph && { ...g.graph, op: '<', threshold: 5 } });
  await show();
  expect(UPlotFake.made[1]?.opts.scales?.y).toBe(undefined);
});

// Red is the firing time alone: the zone of the threshold is there before it.
test('GraphSection tints the zone of the threshold in a neutral color', async () => {
  const root = document.documentElement.style;
  root.setProperty('--muted', '#4f5b6b');
  root.setProperty('--fire', '#b3261e');
  onTestFinished(() => {
    root.removeProperty('--muted');
    root.removeProperty('--fire');
  });
  answers(graph([win('14:18', '15:00', [own])]));
  await show();
  const s = UPlotFake.made[0]?.opts.series[2];
  expect([s?.stroke, s?.fill]).toEqual(['#b3261e', '#4f5b6b26']);
});

// want > have: the threshold is a line of its own points.
test('GraphSection draws a threshold that changes and compares with it', async () => {
  const want: Series = { labels: { pod: 'checkout-2' }, points: [[sec('14:50'), 3], [sec('14:51'), 3]] };
  const g = graph([{ ...win('14:18', '15:00', [want]), bound: [[sec('14:50'), 2], [sec('14:51'), 1]] }]);
  answers({
    ...g,
    graph: g.graph && { ...g.graph, threshold: undefined, bound: 'have{job="ksm"}', bound_query: '(have) and x', more: true },
  });
  const { lines } = await show();
  const chart = UPlotFake.made[0];
  expect(chart?.data).toEqual([[sec('14:50'), sec('14:51')], [3, 3], [2, 1]]);
  expect(chart?.opts.series[2]?.dash).toEqual([6, 4]);
  expect(lines.at(-1)).toBe('3 > 1 at 14:51');
  expect(screen.getByText('> have{job="ksm"} (tinted - the condition holds)')).toBeTruthy();
  expect(screen.getByText('(have) and x')).toBeTruthy();
  expect(screen.getByText(/^The rule has other conditions too/)).toBeTruthy();

  const over = document.createElement('div');
  const u = { over, cursor: { idx: 1, left: 50, top: 20 } } as unknown as uPlot;
  chart?.opts.hooks?.setCursor?.forEach((h) => h?.(u));
  expect(over.textContent).toBe('14:51:00 | 3 | > 1');
});

// The threshold may have points where the values have none, and the reverse.
test('GraphSection draws a threshold at its own times', async () => {
  const want: Series = { labels: { pod: 'checkout-2' }, points: [[sec('14:50'), 3], [sec('14:53'), 4]] };
  const g = graph([
    { ...win('14:18', '15:00', [want]), bound: [[sec('14:50'), 2], [sec('14:51'), 10], [sec('14:53'), 5], [sec('14:54'), 1]] },
  ]);
  answers({ ...g, graph: g.graph && { ...g.graph, threshold: undefined, bound: 'have' } });
  const { lines } = await show();
  expect(UPlotFake.made[0]?.data).toEqual([
    [sec('14:50'), sec('14:51'), sec('14:53'), sec('14:54')],
    [3, null, 4, null],
    [2, 10, 5, 1],
  ]);
  expect(lines.at(-1)).toBe('4 <= 5 at 14:53, rising');
});

// The server found no one series for it.
test('GraphSection draws the values alone in a window without its threshold', async () => {
  const g = graph([win('14:18', '15:00', [own])]);
  answers({ ...g, graph: g.graph && { ...g.graph, threshold: undefined, bound: 'have' } });
  const { container, lines } = await show();
  expect(UPlotFake.made[0]?.data).toHaveLength(2);
  expect(container.querySelector('.swatch.threshold')).toBe(null);
  expect(lines.at(-1)).toBe('0.9 at 14:50, rising');
  expect(screen.queryByText(/^The rule has other conditions too/)).toBe(null);
});

test('GraphSection labels the value axis in short numbers', async () => {
  answers(graph([win('14:18', '15:00', [own])]));
  await show();
  const u = UPlotFake.made[0];
  const values = u?.opts.axes?.[1]?.values as unknown as (u: unknown, splits: number[]) => string[];
  expect(values(u, [0, 0.1 + 0.2, 2_500_000])).toEqual(['0', '0.3', '2.5M']);
});

// Over 6 h the graph is the first hour and the last one: each says which,
// the last how long lies between them.
test('GraphSection names the start and the last hour of a long firing', async () => {
  answers(graph([win('02:00', '03:00', [own]), win('14:18', '15:00', [own])]));
  await show();
  await tick(0);
  expect(screen.getByText('Start: 02:00 - 03:00')).toBeTruthy();
  expect(screen.getByText('Last hour: 14:18 - 15:00 (11h 18m skipped)')).toBeTruthy();
});

// Side by side where there is room, as the charts of the pod resources.
test('GraphSection puts the charts of both windows into one row', async () => {
  answers(graph([win('02:00', '03:00', [own]), win('14:18', '15:00', [own])]));
  const { container } = await show();
  const rows = [...container.querySelectorAll('.chart-windows')];
  expect(rows.map((r) => [...r.children].map((c) => c.tagName))).toEqual([['FIGURE', 'FIGURE']]);
  expect(UPlotFake.made.map((c) => c.opts.height)).toEqual([140, 140]);
  // Room for the plot and for three labels of its value axis.
  expect(UPlotFake.made[0]?.opts.axes?.map((a) => [a.size, a.space])).toEqual([
    [30, undefined],
    [expect.any(Function), 15],
  ]);
});

test('GraphSection gives one window its time alone', async () => {
  answers(graph([win('14:18', '15:00', [own])]));
  await show();
  await tick(0);
  expect(screen.getByText('14:18 - 15:00')).toBeTruthy();
});

test('GraphSection shows the values under the cursor beside it', async () => {
  answers(graph([win('14:18', '15:00', [other, own])]));
  await show();
  const chart = UPlotFake.made[0];
  const over = document.createElement('div');
  const move = (cursor: Partial<uPlot.Cursor>) => {
    const u = { over, cursor, data: chart?.data };
    chart?.opts.hooks?.setCursor?.forEach((h) => h?.(u as unknown as uPlot));
    return over.querySelector<HTMLElement>('.graph-tip');
  };
  // Each series named by the labels the others lack; not the threshold.
  const tip = move({ idx: 1, left: 50, top: 20 });
  expect(tip?.textContent).toBe('14:50:30 | pod="checkout-2" 0.9');
  expect(tip?.hidden).toBe(false);
  expect(move({ idx: 2, left: 60, top: 20 })?.textContent).toBe('14:51:00 | pod="checkout-1" 0.2');
  // Off the plot: gone.
  expect(move({ idx: null, left: -10, top: -10 })?.hidden).toBe(true);
  expect(over.querySelectorAll('.graph-tip')).toHaveLength(1);
});

// tipPlace draws a graph with a plot of 600 px by plotHeight and a box under the
// cursor of 150 px by tipHeight, and returns where a cursor puts that box.
async function tipPlace(plotHeight: number, tipHeight: number) {
  answers(graph([win('14:18', '15:00', [other, own])]));
  await show();
  const chart = UPlotFake.made[0];
  const over = document.createElement('div');
  Object.defineProperties(over, { clientWidth: { value: 600 }, clientHeight: { value: plotHeight } });
  vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockReturnValue(150);
  vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockReturnValue(tipHeight);
  onTestFinished(() => void vi.restoreAllMocks());
  return (left: number, top: number) => {
    const u = { over, cursor: { idx: 1, left, top }, data: chart?.data };
    chart?.opts.hooks?.setCursor?.forEach((h) => h?.(u as unknown as uPlot));
    const tip = over.querySelector<HTMLElement>('.graph-tip');
    return [tip?.style.left, tip?.style.top];
  };
}

test('GraphSection keeps the box under the cursor inside the plot', async () => {
  const move = await tipPlace(200, 40);
  // Below right of the cursor where it fits.
  expect(move(50, 20)).toEqual(['62px', '32px']);
  // Left of it at the right edge, above it at the bottom.
  expect(move(500, 170)).toEqual(['338px', '118px']);
});

// Over the plot it would hide the lines it tells of.
test('GraphSection puts a box that fits neither below nor above the cursor under the time axis', async () => {
  const move = await tipPlace(93, 64);
  // Below and above to the last pixel, with 12 px to the cursor.
  expect([move(50, 17), move(50, 76)]).toEqual([['62px', '29px'], ['62px', '0px']]);
  // The plot, then the 30 px of the time axis.
  expect([move(50, 18), move(500, 75)]).toEqual([['62px', '123px'], ['338px', '123px']]);
});

// The window of jsdom is 768 px high; under the plot the box takes 94 px.
test('GraphSection puts the box above a plot at the bottom of the window', async () => {
  const move = await tipPlace(93, 64);
  const plotAt = (top: number, bottom: number) =>
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ top, bottom } as DOMRect);
  const cases: [top: number, bottom: number, place: string][] = [
    [581, 674, '123px'], // room under it, to the last pixel
    [582, 675, '-64px'],
    [64, 675, '-64px'], // room above it, to the last pixel
    [63, 675, '123px'], // no room on either side
  ];
  for (const [top, bottom, place] of cases) {
    plotAt(top, bottom);
    expect([top, bottom, move(50, 45)[1]]).toEqual([top, bottom, place]);
  }
  // Beside the cursor it is on the plot, wherever that stands.
  plotAt(582, 675);
  expect([move(50, 17)[1], move(50, 76)[1]]).toEqual(['29px', '0px']);
});

test('GraphSection draws the chart again in the colors of a new theme, its cursor box too', async () => {
  answers(graph([win('14:18', '15:00', [own])]));
  const root = document.documentElement.style;
  root.setProperty('--chart-1', '#1a56b0');
  await show();
  root.setProperty('--chart-1', '#86b4ff');
  document.documentElement.dataset.theme = 'dark';
  await tick(0);
  root.removeProperty('--chart-1');
  expect(UPlotFake.made.map((c) => [c.destroyed, c.opts.series[1]?.stroke])).toEqual([
    [true, '#1a56b0'],
    [false, '#86b4ff'],
  ]);
  // The cursor box takes its colors from the stylesheet; the new chart has it too.
  expect(UPlotFake.made[1]?.opts.hooks?.setCursor).toHaveLength(1);
});

test('GraphSection says how many series it shows', async () => {
  answers(graph([win('14:18', '15:00', [own], 9)]));
  await show();
  expect(screen.getByText('showing 1 of 9 series')).toBeTruthy();
});

test('GraphSection tells why there is no graph and retries', async () => {
  const calls = answers({ status: 'failed', reason: 'tsdb: connection refused' }, graph([win('14:18', '15:00', [own])]));
  await show();
  // The raw reason is for the title alone.
  expect(screen.getByText('Could not build the graph').title).toBe('tsdb: connection refused');
  expect(screen.queryByText(/connection refused/)).toBe(null);
  await tick(15_000);
  expect(calls()).toBe(1);

  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect([calls(), UPlotFake.made.length]).toEqual([2, 1]);
});

// The graph of a resolved alert ends with it and no graph is asked for twice,
// so its last value is of no "now".
test('GraphSection dates the last value of an alert that resolved on another day', async () => {
  const g = graph([win('14:18', '15:00', [own])]);
  answers({ ...g, firing: { start: '2026-12-18T14:48:00Z', end: '2026-12-18T14:51:00Z' } });
  vi.setSystemTime(new Date('2026-12-20T09:00:00Z'));
  const { lines } = await show();
  expect(lines.at(-1)).toBe('0.9 > 0.5 at Dec 18, 14:50, rising');
});

test('GraphSection keeps the raw reason of a stored graph in its title', async () => {
  answers({
    ...graph([win('14:18', '15:00', [own])]),
    source: 'snapshot',
    reason: 'tsdb: connection refused',
  });
  await show();
  expect(screen.getByText('Points stored with the alert; no live data').title).toBe('tsdb: connection refused');
  expect(screen.queryByText(/connection refused/)).toBe(null);
});

test('GraphSection shows series labels as text', async () => {
  answers(graph([win('14:18', '15:00', [{ labels: { pod: '<b>x</b>' }, points: [[sec('14:50'), 1]] }])]));
  const { container, lines } = await show();
  expect(screen.getByText('pod="<b>x</b>"')).toBeTruthy();
  expect(container.querySelector('b')).toBe(null);
  expect(lines.at(-1)).toBe('1 > 0.5 at 14:50');
});

// An alert that will never have a graph, as one that resolved while
// silenced, is answered so: the section stops asking.
test('GraphSection tells why an ok answer has no graph and asks no more', async () => {
  const calls = answers({ status: 'ok', reason: 'not captured: suppressed until it resolved' });
  await show();
  expect(screen.getByText('No graph').title).toBe('not captured: suppressed until it resolved');
  expect(screen.queryByRole('button')).toBe(null);
  await tick(15_000);
  expect(calls()).toBe(1);
});

// Asking again finds no rule either: no retry.
test('GraphSection says no rule was found in words, without a retry', async () => {
  answers({ status: 'no_rule', reason: 'no rule named FwChronic' });
  await show();
  expect(screen.getByText('No rule found for this alert').title).toBe('no rule named FwChronic');
  expect(screen.queryByText(/no rule named/)).toBe(null);
  expect(screen.queryByRole('button')).toBe(null);
});

test('GraphSection offers a retry when its request fails', async () => {
  fetchStub({ 'GET /api/v1/alerts/7/graph': () => json(500, { error: 'internal error' }) });
  await show();
  expect(screen.getByText('Could not load the data.')).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Try again' })).toBeTruthy();
});

test('GraphSection tells the firing time in its legend', async () => {
  answers(graph([win('14:18', '15:00', [own])]));
  const { container } = await show();
  const item = screen.getByText('firing time');
  expect(item.tagName).toBe('LI');
  expect(item.querySelector('.swatch.fire')).toBeTruthy();
  expect(container.querySelectorAll('.legend li')).toHaveLength(3);
});

test('GraphSection keeps the digits that tell the value from the threshold', async () => {
  const g = graph([win('14:18', '15:00', [{ labels: { pod: 'checkout-2' }, points: [[sec('14:50'), 99.97]] }])]);
  answers({ ...g, graph: g.graph && { ...g.graph, threshold: 99.95 } });
  const { lines } = await show();
  expect(lines.at(-1)).toBe('99.97 > 99.95 at 14:50');
});

// The graph goes on past the end of an alert: "0 > 0" would be no fact.
test('GraphSection compares a value back within the threshold as it is', async () => {
  const line = async (v: number, op: string) => {
    const g = graph([win('14:18', '15:00', [{ labels: { pod: 'checkout-2' }, points: [[sec('14:50'), v]] }])]);
    answers({ ...g, graph: g.graph && { ...g.graph, op, threshold: 5 } });
    const { lines } = await show();
    cleanup();
    return lines.at(-1);
  };
  const cases: [number, string, string][] = [
    [6, '>', '6 > 5'],
    [5, '>', '5 <= 5'],
    [4, '<', '4 < 5'],
    [5, '<', '5 >= 5'],
    [5, '>=', '5 >= 5'],
    [4, '>=', '4 < 5'],
    [5, '<=', '5 <= 5'],
    [6, '<=', '6 > 5'],
    [5, '==', '5 == 5'],
    [4, '==', '4 != 5'],
    [4, '!=', '4 != 5'],
    [5, '!=', '5 == 5'],
  ];
  for (const [v, op, want] of cases) {
    expect([v, op, await line(v, op)]).toEqual([v, op, `${want} at 14:50`]);
  }
});

// The start of an old firing may be past the retention of the metrics. Another
// window keeps its plot.
test('GraphSection says that a window has no data instead of an empty plot', async () => {
  const none: Series = { labels: other.labels, points: [] };
  answers(graph([win('12:00', '13:00', [none]), win('14:00', '15:00', [own])]));
  const { container } = await show();
  const [first, last] = [...container.querySelectorAll('figure')];
  expect(first?.querySelector('p')?.textContent).toBe('No data for this time');
  expect(first?.querySelector('.legend')).toBe(null);
  expect(last?.querySelector('p')).toBe(null);
  expect(last?.querySelector('.legend')).toBeTruthy();
  expect(UPlotFake.made).toHaveLength(1);
});
