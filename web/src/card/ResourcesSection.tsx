// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n, { type TFunction } from 'i18next';
import { useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { PodsView, ResourcesResponse, ResourceWindow } from '../api/types';
import { formatTime } from '../lib/format';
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

// Death is when the container of a line last died, and why. Times are Unix
// seconds, that of the start NaN when not known.
type Death = { line: number; started: number; at: number; text: string; oom: boolean };

const gib = 1024 ** 3;

// captionDigits are enough for a glance; the box under the cursor has them all.
const captionDigits = 3;

// memoryUnit is the unit that bytes read well in.
function memoryUnit(bytes: number, t: TFunction): Unit {
  const [key, size] = bytes >= gib ? ['resources.gib', gib] : ['resources.mib', gib / 1024];
  return { size, format: (v, digits) => t(key, { v: num(v, digits) }) };
}

// memoryText is bytes in the unit they read well in, for a glance.
function memoryText(bytes: number, t: TFunction): string {
  const { size, format } = memoryUnit(bytes, t);
  return format(bytes / size, captionDigits);
}

const percent: Format = (v, digits = 6) =>
  new Intl.NumberFormat(i18n.language, { style: 'percent', maximumSignificantDigits: digits }).format(v);

const iso = (sec: number) => new Date(sec * 1000).toISOString();

// resourceColor is the CSS variable with the color of line i: in an order of their
// own, for these charts not to be taken for the graph of the rule.
const resourceColor = (i: number) => `--chart-${[3, 5, 4, 2, 1][i]}`;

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
  const text = (v: number) => (name === 'memory' ? memoryText(v, t) : unit.format(v / unit.size, captionDigits));
  return limit === undefined ? text(value) : t('resources.of', { value: text(value), limit: text(limit) });
}

// ownLimits is the limits of line i that the lines do not share.
function ownLimits(r: ResourcesResponse, i: number, t: TFunction): string {
  const list = [];
  const memory = limitOf(r, 'memory', i);
  if (memory !== undefined && !isShared(r, 'memory')) {
    list.push(memoryText(memory, t));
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

const inWindow = (w: ResourceWindow, at: number) => w.start <= at && at <= w.end;

// deathsOf is the deaths of the containers of r in its windows, in the order of
// time: the last one of each, all that a snapshot with pods knows. A success is none,
// but an OOM kill is one even with the exit code 0, as when it hit a child process.
function deathsOf(r: ResourcesResponse, pods: PodsView | undefined, t: TFunction): Death[] {
  const deaths = (r.lines ?? []).flatMap((l, line) => {
    const pod = pods?.pods.find((p) => p.name === l.pod);
    const d = pod?.containers?.find((c) => c.name === l.container)?.last_terminated;
    if (!d?.finished_at || d.reason === 'Completed' || (!d.reason && d.exit_code === 0)) {
      return [];
    }
    const at = Date.parse(d.finished_at) / 1000;
    const started = Date.parse(d.started_at ?? '') / 1000;
    const text = `${d.reason || t('hint.exit', { code: d.exit_code })} ${formatTime(d.finished_at, undefined, true)}`;
    return r.windows?.some((w) => inWindow(w, at)) ? [{ line, started, at, text, oom: d.reason === 'OOMKilled' }] : [];
  });
  return deaths.sort((a, b) => a.at - b.at);
}

// jumpText says that the memory may have jumped to the limit between two samples
// of w, when the last value before the OOM kill d, of the same run and at most 5
// minutes older, is under 90% of the limit; undefined otherwise. So must be the
// point after d: the last sample before d may be drawn only there.
function jumpText(r: ResourcesResponse, w: ResourceWindow, d: Death, t: TFunction): string | undefined {
  const limit = limitOf(r, 'memory', d.line);
  if (!d.oom || limit === undefined) {
    return undefined;
  }
  const row = w.memory[d.line] ?? [];
  const value = row.findLast((v, j) => {
    const x = w.start + j * w.step;
    return v !== null && x <= d.at && x >= d.at - 300 && !(x < d.started);
  });
  const after = row[Math.floor((d.at - w.start) / w.step) + 1] ?? 0;
  const l = r.lines?.[d.line];
  if (value == null || Math.max(value, after) >= 0.9 * limit || !l) {
    return undefined;
  }
  return t((r.lines?.length ?? 0) > 1 ? 'resources.beforeCrashOf' : 'resources.beforeCrash', {
    name: lineName(l),
    value: memoryText(value, t),
    limit: memoryText(limit, t),
  });
}

// ResourcesSection draws the memory, CPU and CPU throttling of the alert's
// pods against their limits, asking every 5 s while the snapshot, which names
// the pods, is taken. It is not there until the first answer, nor for an alert
// without pods or metrics. pod is the one the alert names, if any. waiting is why
// that pod, or for an alert that names none any pod, has not started. pods, those
// of the snapshot, tell when a container last died, which the charts mark.
export function ResourcesSection({
  id,
  pod,
  waiting,
  pods,
}: {
  id: number;
  pod?: string;
  waiting?: string;
  pods?: PodsView;
}) {
  const { t } = useTranslation();
  const p = usePoll<ResourcesResponse>(`/api/v1/alerts/${id}/resources`, {
    intervalMs: 5000,
    until: (r) => r.status !== 'pending',
  });
  const r = p.data;
  const [axis] = useState(sharedAxis);
  // A chart is drawn again when what it is given is new.
  const drawn = useMemo(() => (r?.status === 'ok' ? resources(r, t) : []), [r, t]);
  const deaths = useMemo(() => (r?.status === 'ok' ? deathsOf(r, pods, t) : []), [r, pods, t]);
  // The same times stay the same array, though each poll of the snapshot brings new pods.
  const times = deaths.map((d) => d.at).join();
  const marks = useMemo(() => (times ? times.split(',').map(Number) : undefined), [times]);
  const failed = p.error || r?.status === 'error';
  if (!failed && (!r || r.status === 'no_target' || r.status === 'not_configured')) {
    return null;
  }
  const { lines = [], total = 0 } = r ?? {};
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
          {waiting
            ? t(pod ? 'resources.ownNotStarted' : 'resources.notStarted', { pod, reason: waiting })
            : t(pod ? 'resources.ownMissing' : 'resources.noData', { pod })}
        </p>
      )}
      {r && drawn.length > 0 && (
        <>
          {/* Without a reason the stored charts are complete: nothing to tell. */}
          {r.source === 'stored' && r.reason && r.until && (
            <p className="muted" title={r.reason}>
              {t('resources.stored', { time: formatTime(r.until) })}
            </p>
          )}
          <div className="chart-windows">
            {windows.map((w, i) => (
              <div key={w.start}>
                <p className="line">{windowTitle(windows, i, t)}</p>
                {drawn.map((c) => (
                  <ResourceChart key={c.name} c={c} i={i} r={r} axis={axis} marks={marks} />
                ))}
              </div>
            ))}
          </div>
          <ul className="legend">
            {lines.map((l, i) => (
              <li key={i}>
                <span className="swatch" style={{ borderColor: `var(${resourceColor(i)})` }} />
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
                    <span className="swatch threshold" style={{ borderColor: `var(${resourceColor(i)})` }} />
                    {`${t('resources.limit')}: ${lineName(l)}`}
                  </li>
                ),
            )}
            {deaths.map((d) => {
              const l = lines[d.line];
              return (
                <li key={`death ${d.line}`}>
                  <span className="swatch death" />
                  {l && lines.length > 1 ? `${d.text}, ${lineName(l)}` : d.text}
                </li>
              );
            })}
            {r.firing && (
              <li>
                <span className="swatch fire" />
                {t('graph.fireBand')}
              </li>
            )}
          </ul>
          {deaths
            .flatMap((d) => (r.windows ?? []).flatMap((w) => jumpText(r, w, d, t) ?? []))
            .map((s) => (
              <p key={s} className="muted">
                {s}
              </p>
            ))}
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
// of the line it is of when there are others. The limit of that line is
// dashed: red when it is that of all lines, else in the color of the line.
// marks are the times of deaths.
function ResourceChart({
  c,
  i,
  r,
  axis,
  marks,
}: {
  c: Resource;
  i: number;
  r: ResourcesResponse;
  axis: SharedAxis;
  marks?: number[];
}) {
  const { t } = useTranslation();
  const { w, last } = c.windows[i] ?? {};
  const line = last && r.lines?.[last.line];
  const color = resourceColor(last?.line ?? 0);
  return (
    <figure>
      <figcaption className="line">
        <span>{t(`resources.${c.name}`)}</span>
        {last && (
          <span>
            {line && r.lines && r.lines.length > 1 && (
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
          colorOf={resourceColor}
          threshold={last.limit === undefined ? undefined : last.limit / c.unit.size}
          thresholdColor={c.shared ? undefined : color}
          firing={r.firing}
          marks={marks}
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
