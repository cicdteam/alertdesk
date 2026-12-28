// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n, { type TFunction } from 'i18next';
import { useEffect, useRef, useSyncExternalStore } from 'react';
import uPlot from 'uplot';
import 'uplot/dist/uPlot.min.css';
import type { GraphResponse, Series, WindowData } from '../api/types';
import { formatDuration, formatTime } from '../lib/format';
import { axisWidth, graphTip, type SharedAxis, timeTicks } from './graphTip';

// ChartWindow is what a chart draws of a window. A null value is a gap in
// its line, even where no other line has a point.
export type ChartWindow = Pick<WindowData, 'start' | 'end' | 'bound'> & {
  // Without a name the box under the cursor tells a series by its labels.
  series: { labels: Series['labels']; name?: string; points: [number, number | null][] }[];
};

type Labeled = Pick<Series, 'labels'>;

// labelText is the labels of s as name="value" pairs.
export function labelText(s: Labeled): string {
  return Object.entries(s.labels)
    .map(([k, v]) => `${k}="${v}"`)
    .join(', ');
}

// tipName is the labels of s that not every series of all shares: what tells
// it from the others under the cursor. None for a series alone.
function tipName(s: Labeled, all: Labeled[]): string {
  return Object.entries(s.labels)
    .filter(([k, v]) => !all.every((o) => o.labels[k] === v))
    .map(([k, v]) => `${k}="${v}"`)
    .join(', ');
}

// num is v with enough digits not to read 99.97 > 99.95 as 100 > 100;
// compact for the large.
export function num(v: number, digits = 6): string {
  return new Intl.NumberFormat(i18n.language, {
    maximumSignificantDigits: digits,
    notation: Math.abs(v) >= 1e4 ? 'compact' : 'standard',
  }).format(v);
}

// zoneEdge is the end of the value scale up to which the condition op holds
// from its threshold; none for an equality.
export const zoneEdge = (op?: string) => (op?.startsWith('>') ? 'max' : op?.startsWith('<') ? 'min' : undefined);

// subscribeTheme calls back when the theme of the page changes.
function subscribeTheme(cb: () => void): () => void {
  const o = new MutationObserver(cb);
  o.observe(document.documentElement, { attributeFilter: ['data-theme'] });
  return () => o.disconnect();
}

const currentTheme = () => document.documentElement.dataset.theme;

// loneValues is the indexes of the values of ys with a gap, or an end of ys, on
// both sides: uPlot draws no line for them.
function loneValues(ys: (number | null)[]): number[] {
  return ys.flatMap((y, i) => (y !== null && ys[i - 1] == null && ys[i + 1] == null ? [i] : []));
}

// lineColor is the CSS variable with the color of line i.
export const lineColor = (i: number) => `--chart-${i + 1}`;

const timeAxisHeight = 30; // px

type ChartProps = {
  w: ChartWindow;
  owned: number; // this many series, first, are the alert's own
  op?: string;
  colorOf?: typeof lineColor;
  threshold?: number; // else w.bound, if any
  thresholdColor?: string; // the CSS variable
  firing?: GraphResponse['firing'];
  marks?: number[]; // times to mark, Unix seconds
  format?: (v: number) => string; // of the values on the axis and under the cursor
  height?: number; // px
  fromZero?: boolean; // the scale of the values starts at 0
  shared?: SharedAxis; // the width of the value axis, one with other charts
  markLone?: boolean; // marks the values between two gaps, which have no line
};

// Chart draws one window, in the colors of the active theme: drawn again when
// the theme changes, resized with its container.
export function Chart({
  w,
  owned,
  op,
  colorOf = lineColor,
  threshold,
  thresholdColor = '--fire',
  firing,
  marks,
  format = num,
  height = 140,
  fromZero = false,
  shared,
  markLone = false,
}: ChartProps) {
  const ref = useRef<HTMLDivElement>(null);
  const theme = useSyncExternalStore(subscribeTheme, currentTheme);
  useEffect(() => {
    const el = ref.current;
    if (!el) {
      return;
    }
    const css = getComputedStyle(document.documentElement);
    const color = (name: string) => css.getPropertyValue(name).trim();
    const fire = color('--fire');
    const axis = {
      stroke: color('--muted'),
      grid: { stroke: color('--border'), width: 1 },
      ticks: { stroke: color('--border'), width: 1 },
    };
    // One x for all lines: a line lacks a point where the others have one.
    const lines = [...w.series.map((s) => s.points), w.bound ?? []];
    const xs = [...new Set(lines.flatMap((points) => points.map(([x]) => x)))].sort((a, b) => a - b);
    const ys = w.series.map((s) => {
      const at = new Map(s.points);
      return xs.map((x) => at.get(x) ?? null);
    });
    const series: uPlot.Series[] = [
      {},
      ...w.series.map((s, i) => {
        const stroke = color(colorOf(i));
        return {
          label: labelText(s),
          stroke,
          width: i < owned ? 2 : 1,
          // uPlot fills points white, in the dark theme too.
          ...(markLone && { points: { filter: loneValues(ys[i] ?? []), fill: stroke } }),
        };
      }),
    ];
    const data: uPlot.AlignedData = [xs, ...ys];
    const boundAt = new Map(w.bound);
    const bounds = threshold !== undefined ? xs.map(() => threshold) : w.bound && xs.map((x) => boundAt.get(x) ?? null);
    if (bounds) {
      const edge = zoneEdge(op);
      series.push({
        label: op,
        stroke: color(thresholdColor),
        dash: [6, 4],
        width: 2, // as the alert's own line, to be seen on top of it
        points: { show: false },
        ...(edge && { fill: `${color('--muted')}26`, fillTo: (u: uPlot) => u.scales.y?.[edge] ?? 0 }),
      });
      data.push(bounds);
    }
    // uPlot gives these a scale of 0 - 100.
    const onlyZeros = [...ys, bounds ?? []].every((line) => line.every((v) => !v));
    // The firing interval: a red tint of the whole height, over the neutral zone
    // of the threshold, and a line at each end of it that is on the plot.
    const markFiring = (u: uPlot) => {
      if (!firing) {
        return;
      }
      const end = firing.end ? Date.parse(firing.end) : Date.now();
      const { left, top, width, height } = u.bbox;
      const from = u.valToPos(Date.parse(firing.start) / 1000, 'x', true);
      const to = u.valToPos(end / 1000, 'x', true);
      const [x0, x1] = [Math.max(left, from), Math.min(left + width, to)];
      if (x1 > x0) {
        const px = window.devicePixelRatio;
        u.ctx.save();
        u.ctx.fillStyle = fire;
        u.ctx.globalAlpha = 0.15;
        u.ctx.fillRect(x0, top, x1 - x0, height);
        u.ctx.globalAlpha = 1;
        if (from >= left) {
          u.ctx.fillRect(x0, top, px, height);
        }
        if (firing.end && to <= left + width) {
          u.ctx.fillRect(x1 - px, top, px, height);
        }
        u.ctx.restore();
      }
    };
    // A dashed line under a wedge at each of marks on the plot: its shape tells it
    // from the edges of the firing time, often a few px away, not its color alone.
    const drawMarks = (u: uPlot) => {
      const { left, top, width, height } = u.bbox;
      const px = window.devicePixelRatio;
      for (const mark of marks ?? []) {
        const x = u.valToPos(mark, 'x', true);
        if (x < left || x > left + width) {
          continue;
        }
        u.ctx.save();
        u.ctx.strokeStyle = u.ctx.fillStyle = color('--fg');
        u.ctx.lineWidth = 2 * px;
        u.ctx.setLineDash([4 * px, 3 * px]);
        u.ctx.beginPath();
        u.ctx.moveTo(x, top);
        u.ctx.lineTo(x, top + height);
        u.ctx.stroke();
        u.ctx.beginPath();
        u.ctx.moveTo(x - 5 * px, top);
        u.ctx.lineTo(x + 5 * px, top);
        u.ctx.lineTo(x, top + 7 * px);
        u.ctx.fill();
        u.ctx.restore();
      }
    };
    // The values under the cursor, with a threshold that changes, in a box
    // beside it; its colors follow the theme from the stylesheet.
    const names = w.series.map((s) => s.name ?? tipName(s, w.series));
    const told = [...ys];
    if (threshold === undefined && bounds) {
      names.push(op ?? '');
      told.push(bounds);
    }
    let tip: HTMLDivElement | undefined;
    const showTip = (u: uPlot) => {
      const { idx, left = -1, top = 0 } = u.cursor;
      tip ??= u.over.appendChild(Object.assign(document.createElement('div'), { className: 'graph-tip' }));
      const x = idx == null || left < 0 ? undefined : xs[idx];
      tip.hidden = x === undefined;
      if (idx == null || x === undefined) {
        return;
      }
      tip.textContent = graphTip(x, told.map((y) => y[idx]), names, format);
      // Below right of the cursor, or left of it and above it where the plot
      // has no room. With no room above either it stands off the plot, not to
      // hide the lines: under the time axis, or above the plot where the window
      // would cut it there.
      const room = u.over.clientWidth - left - 12;
      tip.style.left = `${tip.offsetWidth > room ? Math.max(0, left - 12 - tip.offsetWidth) : left + 12}px`;
      const plot = u.over.clientHeight;
      const above = top - 12 - tip.offsetHeight;
      const at = u.over.getBoundingClientRect();
      const cut = at.bottom + timeAxisHeight + tip.offsetHeight > window.innerHeight && at.top >= tip.offsetHeight;
      const off = cut ? -tip.offsetHeight : plot + timeAxisHeight;
      tip.style.top = `${tip.offsetHeight <= plot - top - 12 ? top + 12 : above >= 0 ? above : off}px`;
    };
    const u = new uPlot(
      {
        width: el.clientWidth,
        height,
        legend: { show: false },
        scales: {
          x: { time: true, range: [Date.parse(w.start) / 1000, Date.parse(w.end) / 1000] },
          ...((onlyZeros || fromZero) && { y: { range: [0, onlyZeros ? 1 : null] } }),
        },
        axes: [
          {
            ...axis,
            values: (_: uPlot, splits: number[]) => timeTicks(splits),
            // The axes of uPlot leave a chart this low half its height and one
            // value label.
            size: timeAxisHeight,
          },
          {
            ...axis,
            values: (_: uPlot, splits: number[]) => splits.map((v) => format(v)),
            size: (u: uPlot, labels: string[] | null) => shared?.width(u, labels) ?? axisWidth(labels),
            // Closer on a scale that may start anywhere: three labels at least.
            space: fromZero ? 20 : 15,
          },
        ],
        series,
        hooks: { draw: [markFiring, drawMarks], setCursor: [showTip] },
      },
      data,
      el,
    );
    const leave = shared?.join(u);
    // jsdom has no ResizeObserver.
    const ro =
      typeof ResizeObserver === 'function'
        ? new ResizeObserver(() => u.setSize({ width: el.clientWidth, height }))
        : undefined;
    ro?.observe(el);
    return () => {
      ro?.disconnect();
      leave?.();
      u.destroy();
    };
  }, [w, owned, op, colorOf, threshold, thresholdColor, firing, marks, format, height, fromZero, shared, markLone, theme]);
  return <div ref={ref} />;
}

// windowTitle says when window i of ws is. Two windows are the first hour of
// a long firing and the last one, with the time between them left out.
export function windowTitle(ws: Pick<WindowData, 'start' | 'end'>[], i: number, t: TFunction): string {
  const w = ws[i];
  if (!w) {
    return '';
  }
  const span = { from: formatTime(w.start), to: formatTime(w.end) };
  if (ws.length !== 2) {
    return t('graph.window', span);
  }
  if (i === 0) {
    return t('graph.windowStart', span);
  }
  const gap = Date.parse(w.start) - Date.parse(ws[0]?.end ?? w.start);
  return t('graph.windowLast', { ...span, gap: formatDuration(gap) });
}
