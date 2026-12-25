// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n, { type TFunction } from 'i18next';
import { useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { ResourcesResponse } from '../api/types';
import { usePoll } from '../lib/usePoll';
import { Chart, type ChartWindow, num, windowTitle } from './Chart';
import { type SharedAxis, sharedAxis } from './graphTip';
import { Section } from './Section';

type Format = (v: number, digits?: number) => string;

type Unit = { size: number; format: Format };

type Name = 'memory' | 'cpu' | 'throttling';

// Last is the last value of the first line that has one, that line and its
// limit: what a chart tells in its caption. In bytes or cores.
type Last = { line: number; value: number; limit?: number };

type Resource = {
  name: Name;
  unit: Unit; // of the chart
  shared: boolean; // every line has the same limit, or none has one
  windows: { w: ChartWindow; last?: Last }[];
};

const gib = 1024 ** 3;

// captionDigits are enough for a glance; the box under the cursor has them all.
const captionDigits = 3;

// memoryUnit is the unit that bytes read well in.
function memoryUnit(bytes: number, t: TFunction): Unit {
  const [key, size] = bytes >= gib ? ['resources.gib', gib] : ['resources.mib', gib / 1024];
  return { size, format: (v, digits) => t(key, { v: num(v, digits) }) };
}

const percent: Format = (v, digits = 6) =>
  new Intl.NumberFormat(i18n.language, { style: 'percent', maximumSignificantDigits: digits }).format(v);

const iso = (sec: number) => new Date(sec * 1000).toISOString();

const lineName = (l: { pod: string; container: string }) => `${l.pod} / ${l.container}`;

// limitOf is the limit of line i of r, if any; throttling has none.
function limitOf(r: ResourcesResponse, name: Name, i: number): number | undefined {
  return name === 'throttling' ? undefined : r.limits?.[i]?.[name];
}

function lastOf(r: ResourcesResponse, name: Name, rows: (number | null)[][]): Last | undefined {
  for (const [line, row] of rows.entries()) {
    const value = row.findLast((v) => v !== null);
    if (value != null) {
      return { line, value, limit: limitOf(r, name, line) };
    }
  }
  return undefined;
}

const isShared = (r: ResourcesResponse, name: Name) =>
  (r.limits ?? []).every((_, i) => limitOf(r, name, i) === limitOf(r, name, 0));

// caption is l as text, the value and the limit each in the unit it reads well
// in: the chart may be in GiB for the sake of another line.
function caption({ name, unit }: Resource, { value, limit }: Last, t: TFunction): string {
  const text = (v: number) => {
    const { size, format } = name === 'memory' ? memoryUnit(v, t) : unit;
    return format(v / size, captionDigits);
  };
  return limit === undefined ? text(value) : t('resources.of', { value: text(value), limit: text(limit) });
}

// ownLimits is the limits of line i that the lines do not share.
function ownLimits(r: ResourcesResponse, i: number, t: TFunction): string {
  const list = [];
  const memory = limitOf(r, 'memory', i);
  if (memory !== undefined && !isShared(r, 'memory')) {
    const { size, format } = memoryUnit(memory, t);
    list.push(format(memory / size, captionDigits));
  }
  const cpu = limitOf(r, 'cpu', i);
  if (cpu !== undefined && !isShared(r, 'cpu')) {
    list.push(`CPU ${num(cpu, captionDigits)}`);
  }
  return list.length > 0 ? t('resources.limits', { list: list.join(', ') }) : '';
}

// resource is what to draw of one resource of r, in the unit that unitOf
// gives for the largest value or limit on its charts.
function resource(r: ResourcesResponse, name: Name, unitOf: (peak: number) => Unit): Resource {
  const { lines = [], windows = [] } = r;
  const lasts = windows.map((w) => lastOf(r, name, w[name]));
  const unit = unitOf(
    Math.max(0, ...lasts.map((l) => l?.limit ?? 0), ...windows.flatMap((w) => w[name].flat().map((v) => v ?? 0))),
  );
  return {
    name,
    unit,
    shared: isShared(r, name),
    windows: windows.map((w, k) => ({
      last: lasts[k],
      w: {
        start: iso(w.start),
        end: iso(w.end),
        series: lines.map((l, i) => ({
          labels: { ...l },
          name: lines.length > 1 ? lineName(l) : undefined,
          points: (w[name][i] ?? []).map((v, j) => [w.start + j * w.step, v && v / unit.size]),
        })),
      },
    })),
  };
}

// resources is what to draw of r. Throttling without a value is that of
// containers without a CPU limit: left out, unless its query failed.
function resources(r: ResourcesResponse, t: TFunction): Resource[] {
  const throttling = resource(r, 'throttling', () => ({ size: 1, format: percent }));
  return [
    resource(r, 'memory', (peak) => memoryUnit(peak, t)),
    resource(r, 'cpu', () => ({ size: 1, format: num })),
    ...(r.failed?.includes('throttling') || throttling.windows.some((w) => w.last) ? [throttling] : []),
  ];
}

// ResourcesSection draws the memory, CPU and CPU throttling of the alert's
// pods against their limits, asking every 5 s while the snapshot, which names
// the pods, is taken. It is not there until the first answer, nor for an alert
// without pods or metrics. When pod, which the alert is about, has no line, it
// says so: the charts are of its neighbors alone. waiting is why that pod, or
// for an alert that names none any pod, has not started.
export function ResourcesSection({ id, pod, waiting }: { id: number; pod?: string; waiting?: string }) {
  const { t } = useTranslation();
  const p = usePoll<ResourcesResponse>(`/api/v1/alerts/${id}/resources`, {
    intervalMs: 5000,
    until: (r) => r.status !== 'pending',
  });
  const r = p.data;
  const [axis] = useState(sharedAxis);
  // A chart is drawn again when what it is given is new.
  const drawn = useMemo(() => (r?.status === 'ok' ? resources(r, t) : []), [r, t]);
  const failed = p.error || r?.status === 'error';
  if (!failed && (!r || r.status === 'no_target' || r.status === 'not_configured')) {
    return null;
  }
  const { lines = [], total = 0 } = r ?? {};
  const missing = !!pod && !lines.some((l) => l.pod === pod);
  const windows = drawn[0]?.windows.map((x) => x.w) ?? [];
  // The charts that draw the limit of all lines, and that of line i alone.
  const drawsLimit = (shared: boolean, i?: number) =>
    drawn.some(
      (c) =>
        c.shared === shared &&
        c.windows.some(({ last }) => last?.limit !== undefined && (i === undefined || last.line === i)),
    );
  return (
    <Section
      title={t('resources.title')}
      state={failed ? 'error' : 'ready'}
      error={t('resources.failed')}
      errorTitle={r?.reason}
      onRetry={p.reload}
    >
      {!failed && r?.status === 'pending' && <p className="muted">{t('resources.pending')}</p>}
      {r?.status === 'no_data' && (
        <p className="muted">
          {waiting ? t('resources.notStarted', { reason: waiting }) : t('resources.noData')}
        </p>
      )}
      {r && drawn.length > 0 && (
        <>
          {missing && (
            <p>
              {waiting
                ? t('resources.ownNotStarted', { pod, reason: waiting })
                : t('resources.ownMissing', { pod })}
            </p>
          )}
          <div className="chart-windows">
            {windows.map((w, i) => (
              <div key={w.start}>
                <p className="line">{windowTitle(windows, i, t)}</p>
                {drawn.map((c) => (
                  <ResourceChart key={c.name} c={c} i={i} r={r} named={missing || lines.length > 1} axis={axis} />
                ))}
              </div>
            ))}
          </div>
          <ul className="legend">
            {lines.map((l, i) => (
              <li key={i}>
                <span className="swatch" style={{ borderColor: `var(--chart-${i + 1})` }} />
                {[lineName(l), ownLimits(r, i, t)].filter(Boolean).join(', ')}
              </li>
            ))}
            {drawsLimit(true) && (
              <li>
                <span className="swatch threshold" />
                {t('resources.limit')}
              </li>
            )}
            {lines.map(
              (l, i) =>
                drawsLimit(false, i) && (
                  <li key={`limit ${i}`}>
                    <span className="swatch threshold" style={{ borderColor: `var(--chart-${i + 1})` }} />
                    {`${t('resources.limit')}: ${lineName(l)}`}
                  </li>
                ),
            )}
            {r.firing && (
              <li>
                <span className="swatch fire" />
                {t('graph.fireBand')}
              </li>
            )}
          </ul>
          {/* total counts lines without data too: with fewer than 5 it tells no cut. */}
          {lines.length === 5 && total > 5 && (
            <p className="muted">{t('graph.cut', { count: total, shown: 5 })}</p>
          )}
        </>
      )}
    </Section>
  );
}

// ResourceChart is window i of c under its last value as text, with the swatch
// of the line it is of when named. The limit of that line is
// dashed: red when it is that of all lines, else in the color of the line.
function ResourceChart({
  c,
  i,
  r,
  named,
  axis,
}: {
  c: Resource;
  i: number;
  r: ResourcesResponse;
  named: boolean; // the caption can be taken for that of another container
  axis: SharedAxis;
}) {
  const { t } = useTranslation();
  const { w, last } = c.windows[i] ?? {};
  const line = last && r.lines?.[last.line];
  const color = `--chart-${(last?.line ?? 0) + 1}`;
  return (
    <figure>
      <figcaption className="line">
        <span>{t(`resources.${c.name}`)}</span>
        {last && (
          <span>
            {line && named && (
              <span className="swatch" role="img" aria-label={lineName(line)} style={{ borderColor: `var(${color})` }} />
            )}
            <strong>{caption(c, last, t)}</strong>
          </span>
        )}
      </figcaption>
      {w && last ? (
        <Chart
          w={w}
          owned={w.series.length}
          threshold={last.limit === undefined ? undefined : last.limit / c.unit.size}
          thresholdColor={c.shared ? undefined : color}
          firing={r.firing}
          format={c.unit.format}
          height={120}
          fromZero
          shared={axis}
          markLone
        />
      ) : (
        <p className="muted">{t(r.failed?.includes(c.name) ? 'resources.failed' : 'resources.noData')}</p>
      )}
    </figure>
  );
}
