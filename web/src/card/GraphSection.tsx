// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n, { type TFunction } from 'i18next';
import { useEffect, useMemo, useRef, useSyncExternalStore } from 'react';
import { useTranslation } from 'react-i18next';
import uPlot from 'uplot';
import 'uplot/dist/uPlot.min.css';
import type { Graph, GraphResponse, Series, WindowData } from '../api/types';
import { formatDuration, formatTime } from '../lib/format';
import { usePoll } from '../lib/usePoll';
import { graphTip, timeTicks } from './graphTip';
import { Section } from './Section';

type Labels = Record<string, string>;

const height = 200;

// own tells the alert's own series: all its labels but the metric name are
// the alert's.
function own(s: Series, labels: Labels): boolean {
  return Object.entries(s.labels).every(([k, v]) => k === '__name__' || labels[k] === v);
}

// labelText is the labels of s as name="value" pairs.
function labelText(s: Series): string {
  return Object.entries(s.labels)
    .map(([k, v]) => `${k}="${v}"`)
    .join(', ');
}

// tipName is the labels of s that not every series of all shares: what tells
// it from the others under the cursor. None for a series alone.
function tipName(s: Series, all: Series[]): string {
  return Object.entries(s.labels)
    .filter(([k, v]) => !all.every((o) => o.labels[k] === v))
    .map(([k, v]) => `${k}="${v}"`)
    .join(', ');
}

// num is v with enough digits not to read 99.97 > 99.95 as 100 > 100;
// compact for the large.
function num(v: number): string {
  return new Intl.NumberFormat(i18n.language, {
    maximumSignificantDigits: 6,
    notation: Math.abs(v) >= 1e4 ? 'compact' : 'standard',
  }).format(v);
}

// relations are the operators of a rule, each with what it tells and the
// operator that tells the opposite.
const relations: Record<string, [holds: (v: number, bound: number) => boolean, opposite: string]> = {
  '>': [(v, b) => v > b, '<='],
  '>=': [(v, b) => v >= b, '<'],
  '<': [(v, b) => v < b, '>='],
  '<=': [(v, b) => v <= b, '>'],
  '==': [(v, b) => v === b, '!='],
  '!=': [(v, b) => v !== b, '=='],
};

// compared is v against the threshold of g as it stands: a value back within
// it, as after the alert, is "0 <= 0", not the "0 > 0" of the rule.
function compared(v: number, g: Graph): string {
  if (!g.op || g.threshold === undefined) {
    return num(v);
  }
  const [holds, opposite] = relations[g.op] ?? [];
  return `${num(v)} ${holds && opposite && !holds(v, g.threshold) ? opposite : g.op} ${num(g.threshold)}`;
}

// subscribeTheme calls back when the theme of the page changes.
function subscribeTheme(cb: () => void): () => void {
  const o = new MutationObserver(cb);
  o.observe(document.documentElement, { attributeFilter: ['data-theme'] });
  return () => o.disconnect();
}

const currentTheme = () => document.documentElement.dataset.theme;

type ChartProps = {
  w: WindowData;
  owned: number; // this many series, first, are the alert's own
  threshold?: number;
  bound?: string; // "<op> <threshold>"
  firing?: GraphResponse['firing'];
};

// Chart draws one window, in the colors of the active theme: drawn again when
// the theme changes, resized with its container.
function Chart({ w, owned, threshold, bound, firing }: ChartProps) {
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
    // One x for all series: a series lacks a point where the others have one.
    const xs = [...new Set(w.series.flatMap((s) => s.points.map(([x]) => x)))].sort((a, b) => a - b);
    const ys = w.series.map((s) => {
      const at = new Map(s.points);
      return xs.map((x) => at.get(x) ?? null);
    });
    const series: uPlot.Series[] = [
      {},
      ...w.series.map((s, i) => ({ label: labelText(s), stroke: color(`--chart-${i + 1}`), width: i < owned ? 2 : 1 })),
    ];
    const data: uPlot.AlignedData = [xs, ...ys];
    if (threshold !== undefined) {
      series.push({ label: bound, stroke: fire, dash: [6, 4], width: 1, points: { show: false } });
      data.push(xs.map(() => threshold));
    }
    // The firing interval, shaded over the plot.
    const shade = (u: uPlot) => {
      if (!firing) {
        return;
      }
      const end = firing.end ? Date.parse(firing.end) : Date.now();
      const x0 = Math.max(u.bbox.left, u.valToPos(Date.parse(firing.start) / 1000, 'x', true));
      const x1 = Math.min(u.bbox.left + u.bbox.width, u.valToPos(end / 1000, 'x', true));
      if (x1 > x0) {
        u.ctx.save();
        u.ctx.globalAlpha = 0.15;
        u.ctx.fillStyle = fire;
        u.ctx.fillRect(x0, u.bbox.top, x1 - x0, u.bbox.height);
        u.ctx.restore();
      }
    };
    // The values under the cursor, the threshold's left out, in a box beside
    // it; its colors follow the theme from the stylesheet.
    const names = w.series.map((s) => tipName(s, w.series));
    let tip: HTMLDivElement | undefined;
    const showTip = (u: uPlot) => {
      const { idx, left = -1, top = 0 } = u.cursor;
      tip ??= u.over.appendChild(Object.assign(document.createElement('div'), { className: 'graph-tip' }));
      const x = idx == null || left < 0 ? undefined : xs[idx];
      tip.hidden = x === undefined;
      if (idx == null || x === undefined) {
        return;
      }
      tip.textContent = graphTip(x, ys.map((y) => y[idx]), names, num);
      // Below right of the cursor, or left of it and above it where the plot
      // has no room.
      const room = u.over.clientWidth - left - 12;
      tip.style.left = `${tip.offsetWidth > room ? Math.max(0, left - 12 - tip.offsetWidth) : left + 12}px`;
      const below = u.over.clientHeight - top - 12;
      tip.style.top = `${tip.offsetHeight > below ? Math.max(0, top - 12 - tip.offsetHeight) : top + 12}px`;
    };
    const u = new uPlot(
      {
        width: el.clientWidth,
        height,
        legend: { show: false },
        scales: { x: { time: true, range: [Date.parse(w.start) / 1000, Date.parse(w.end) / 1000] } },
        axes: [
          {
            ...axis,
            // A narrow plot, a phone's, gets fewer time labels: a dated one is wide.
            space: (_u, _i, _min, _max, width) => (width < 500 ? 80 : 50),
            values: (_: uPlot, splits: number[]) => timeTicks(splits),
          },
          {
            ...axis,
            values: (_: uPlot, splits: number[]) => splits.map(num),
            // As wide as its longest label, about 7 px a character.
            size: (_: uPlot, values: string[] | null) =>
              Math.max(50, 20 + 7 * Math.max(0, ...(values ?? []).map((v) => v.length))),
          },
        ],
        series,
        hooks: { draw: [shade], setCursor: [showTip] },
      },
      data,
      el,
    );
    // jsdom has no ResizeObserver.
    const ro =
      typeof ResizeObserver === 'function'
        ? new ResizeObserver(() => u.setSize({ width: el.clientWidth, height }))
        : undefined;
    ro?.observe(el);
    return () => {
      ro?.disconnect();
      u.destroy();
    };
  }, [w, owned, threshold, bound, firing, theme]);
  return <div ref={ref} />;
}

// windowTitle says when window i of ws is. Two windows are the first hour of
// a long firing and the last one, with the time between them left out.
function windowTitle(ws: WindowData[], i: number, t: TFunction): string {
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

// GraphSection draws the left side of the alert's rule around its firing,
// with the threshold, asking every 5 s while the graph is collected. It
// reports the last value against the threshold, and of when it is, through
// onValueLine.
export function GraphSection({
  id,
  labels,
  onValueLine,
}: {
  id: number;
  labels: Labels;
  onValueLine: (line: string | undefined) => void;
}) {
  const { t } = useTranslation();
  const p = usePoll<GraphResponse>(`/api/v1/alerts/${id}/graph`, {
    intervalMs: 5000,
    until: (r) => r.status !== 'pending',
  });
  const r = p.data;
  const g = r?.graph;
  // The labels of an alert do not change, but the object does on every poll.
  const labelsKey = JSON.stringify(labels);
  const windows = useMemo(() => {
    const l = JSON.parse(labelsKey) as Labels;
    return (g?.windows ?? []).map((w) => {
      const series = w.series.toSorted((a, b) => Number(own(b, l)) - Number(own(a, l)));
      return { w: { ...w, series }, owned: series.filter((s) => own(s, l)).length };
    });
  }, [g, labelsKey]);

  const bound = g?.op && g.threshold !== undefined ? `${g.op} ${num(g.threshold)}` : undefined;
  // The last two points of the first series of the newest window.
  const points = windows.at(-1)?.w.series[0]?.points ?? [];
  const [last, prev] = [points.at(-1), points.at(-2)];
  const trend = last && prev && last[1] !== prev[1] ? t(last[1] > prev[1] ? 'graph.rising' : 'graph.falling') : '';
  // With its time, not "now": the graph is asked for once, and that of a
  // resolved alert ends with it.
  const line = g && last
    ? [
        t('graph.at', {
          value: compared(last[1], g),
          time: formatTime(new Date(last[0] * 1000).toISOString()),
        }),
        trend,
      ]
        .filter(Boolean)
        .join(', ')
    : undefined;
  useEffect(() => {
    onValueLine(line);
  }, [line, onValueLine]);

  // An ok answer without a graph: no metrics source and no stored points.
  const failed = r && r.status !== 'pending' && !(r.status === 'ok' && g);
  return (
    <Section
      title={t('graph.title')}
      state={failed || (!r && p.error) ? 'error' : r ? 'ready' : 'loading'}
      error={r ? t(r.status === 'ok' ? 'graph.none' : `graph.${r.status}`) : t('poll.failed')}
      errorTitle={r?.reason}
      // Asking again helps only a request or a query that failed.
      onRetry={!r || r.status === 'failed' ? p.reload : undefined}
    >
      {r?.status === 'pending' && <p className="muted">{t('graph.pending')}</p>}
      {r?.source === 'snapshot' && (
        <p className="muted" title={r.reason}>
          {t('graph.stored')}
        </p>
      )}
      {windows.map(({ w, owned }, i) => (
        <figure key={w.start} className="chart">
          <figcaption className="line">
            <span>{windowTitle(windows.map((x) => x.w), i, t)}</span>
            {w.total > w.series.length && (
              <span>{t('graph.cut', { count: w.total, shown: w.series.length })}</span>
            )}
          </figcaption>
          {w.series.some((s) => s.points.length > 0) ? (
            <>
              <Chart w={w} owned={owned} threshold={g?.threshold} bound={bound} firing={r?.firing} />
              <ul className="legend">
                {w.series.map((s, i) => (
                  <li key={i}>
                    <span className="swatch" style={{ borderColor: `var(--chart-${i + 1})` }} />
                    {labelText(s)}
                  </li>
                ))}
                {bound && (
                  <li>
                    <span className="swatch threshold" />
                    {bound}
                  </li>
                )}
                {r?.firing && (
                  <li>
                    <span className="swatch fire" />
                    {t('graph.fireBand')}
                  </li>
                )}
              </ul>
            </>
          ) : (
            <p className="muted">{t('graph.noPoints')}</p>
          )}
        </figure>
      ))}
      {(g || r?.rule) && (
        <details>
          <summary>{t('graph.query')}</summary>
          {g && (
            <>
              <p>{t('graph.sent')}</p>
              <pre className="text">
                <code>{g.query}</code>
              </pre>
            </>
          )}
          {r?.rule && (
            <>
              <p>{t('graph.expr')}</p>
              <pre className="text">
                <code>{r.rule.expr}</code>
              </pre>
            </>
          )}
        </details>
      )}
    </Section>
  );
}
