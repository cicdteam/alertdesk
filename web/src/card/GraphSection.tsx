// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useEffect, useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import type { Graph, GraphResponse, Series, WindowData } from '../api/types';
import { formatTime } from '../lib/format';
import { usePoll } from '../lib/usePoll';
import { Chart, labelText, lineColor, num, windowTitle, zoneEdge } from './Chart';
import { Section } from './Section';

type Labels = Record<string, string>;

// own tells the alert's own series: all its labels but the metric name are
// the alert's.
function own(s: Series, labels: Labels): boolean {
  return Object.entries(s.labels).every(([k, v]) => k === '__name__' || labels[k] === v);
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

// compared is v against the threshold as it stands: a value back within it,
// as after the alert, is "0 <= 0", not the "0 > 0" of the rule.
function compared(v: number, op?: string, threshold?: number): string {
  if (!op || threshold === undefined) {
    return num(v);
  }
  const [holds, opposite] = relations[op] ?? [];
  return `${num(v)} ${holds && opposite && !holds(v, threshold) ? opposite : op} ${num(threshold)}`;
}

// thresholdAt is the threshold of g at x, a time of the window w.
function thresholdAt(g: Graph, w: WindowData, x: number): number | undefined {
  return g.threshold ?? w.bound?.find(([at]) => at === x)?.[1];
}

// GraphSection draws the left side of the alert's rule around its firing,
// against the right one, the threshold, asking every 5 s while the graph is collected. It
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

  // The threshold as the legend tells it.
  const bound =
    g?.op &&
    `${g.op} ${g.threshold === undefined ? g.bound : num(g.threshold)}${zoneEdge(g.op) ? ` ${t('graph.zone')}` : ''}`;
  // The last two points of the first series of the newest window.
  const newest = windows.at(-1)?.w;
  const points = newest?.series[0]?.points ?? [];
  const [last, prev] = [points.at(-1), points.at(-2)];
  const trend = last && prev && last[1] !== prev[1] ? t(last[1] > prev[1] ? 'graph.rising' : 'graph.falling') : '';
  // With its time, not "now": the graph is asked for once, and that of a
  // resolved alert ends with it.
  const line = g && newest && last
    ? [
        t('graph.at', {
          value: compared(last[1], g.op, thresholdAt(g, newest, last[0])),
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
      <div className="chart-windows">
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
                <Chart w={w} owned={owned} op={g?.op} threshold={g?.threshold} firing={r?.firing} />
                <ul className="legend">
                  {w.series.map((s, i) => (
                    <li key={i}>
                      <span className="swatch" style={{ borderColor: `var(${lineColor(i)})` }} />
                      {labelText(s)}
                    </li>
                  ))}
                  {bound && (g?.threshold !== undefined || w.bound) && (
                    <li>
                      <span className={`swatch threshold${zoneEdge(g?.op) ? ' zone' : ''}`} />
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
      </div>
      {g?.more && <p className="muted">{t('graph.more')}</p>}
      {(g || r?.rule) && (
        <details>
          <summary>{t('graph.query')}</summary>
          {g && (
            <>
              <p>{t('graph.sent')}</p>
              <pre className="text">
                <code>{g.query}</code>
              </pre>
              {g.bound_query && (
                <pre className="text">
                  <code>{g.bound_query}</code>
                </pre>
              )}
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
