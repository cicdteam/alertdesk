// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n, { type TFunction } from 'i18next';
import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import type { ResourcesResponse } from '../api/types';
import { usePoll } from '../lib/usePoll';
import { Chart, type ChartWindow, num, windowTitle } from './Chart';
import { Section } from './Section';

type Format = (v: number, digits?: number) => string;

type Resource = {
  name: 'memory' | 'cpu' | 'throttling';
  size: number; // of the unit it is drawn in
  format: Format;
  limit?: number; // the one all lines share, in the unit
  windows: ChartWindow[];
};

const gib = 1024 ** 3;

// captionDigits are all the digits the server sends: those a change of the
// unit adds are noise.
const captionDigits = 4;

// memoryUnit is the unit that bytes read well in.
function memoryUnit(bytes: number, t: TFunction): Pick<Resource, 'size' | 'format'> {
  const [key, size] = bytes >= gib ? ['resources.gib', gib] : ['resources.mib', gib / 1024];
  return { size, format: (v, digits) => t(key, { v: num(v, digits) }) };
}

const percent: Format = (v, digits = 6) =>
  new Intl.NumberFormat(i18n.language, { style: 'percent', maximumSignificantDigits: digits }).format(v);

const iso = (sec: number) => new Date(sec * 1000).toISOString();

// lastValue is that of the first series of w that has one.
function lastValue(w: ChartWindow): number | undefined {
  for (const s of w.series) {
    const last = s.points.findLast(([, v]) => v !== null)?.[1];
    if (last != null) {
      return last;
    }
  }
  return undefined;
}

// sharedLimit is the limit of every line; none when they differ or one has none.
function sharedLimit(r: ResourcesResponse, name: 'memory' | 'cpu'): number | undefined {
  const [first, ...rest] = r.limits ?? [];
  return rest.every((l) => l[name] === first?.[name]) ? first?.[name] : undefined;
}

// ownLimits is the limits of line i that the lines do not share.
function ownLimits(r: ResourcesResponse, i: number, t: TFunction): string {
  const { memory, cpu } = r.limits?.[i] ?? {};
  const list = [];
  if (memory !== undefined && sharedLimit(r, 'memory') === undefined) {
    const { size, format } = memoryUnit(memory, t);
    list.push(format(memory / size, captionDigits));
  }
  if (cpu !== undefined && sharedLimit(r, 'cpu') === undefined) {
    list.push(`CPU ${num(cpu)}`);
  }
  return list.length > 0 ? t('resources.limits', { list: list.join(', ') }) : '';
}

// charts is what to draw of r, each resource in its unit. Throttling without
// a value is that of containers without a CPU limit: left out, unless its
// query failed.
function charts(r: ResourcesResponse, t: TFunction): Resource[] {
  const { lines = [], windows = [] } = r;
  const memoryLimit = sharedLimit(r, 'memory');
  const peak = Math.max(memoryLimit ?? 0, ...windows.flatMap((w) => w.memory.flat().map((v) => v ?? 0)));
  const all: Omit<Resource, 'windows'>[] = [
    { name: 'memory', limit: memoryLimit, ...memoryUnit(peak, t) },
    { name: 'cpu', limit: sharedLimit(r, 'cpu'), size: 1, format: num },
    { name: 'throttling', size: 1, format: percent },
  ];
  return all
    .map(({ name, size, format, limit }) => ({
      name,
      size,
      format,
      limit: limit && limit / size,
      windows: windows.map((w) => ({
        start: iso(w.start),
        end: iso(w.end),
        series: lines.map(({ pod, container }, i) => ({
          labels: { pod, container },
          points: (w[name][i] ?? []).map((v, j): [number, number | null] => [w.start + j * w.step, v && v / size]),
        })),
      })),
    }))
    .filter(
      (c) =>
        c.name !== 'throttling' ||
        r.failed?.includes(c.name) ||
        c.windows.some((w) => lastValue(w) !== undefined),
    );
}

// ResourcesSection draws the memory, CPU and CPU throttling of the alert's
// pods against their limits, asking every 5 s while the snapshot, which names
// the pods, is taken. It is not there until the first answer, nor for an alert
// without pods or metrics. waiting is why a container has not started.
export function ResourcesSection({ id, waiting }: { id: number; waiting?: string }) {
  const { t } = useTranslation();
  const p = usePoll<ResourcesResponse>(`/api/v1/alerts/${id}/resources`, {
    intervalMs: 5000,
    until: (r) => r.status !== 'pending',
  });
  const r = p.data;
  // A chart is drawn again when what it is given is new.
  const drawn = useMemo(() => (r?.status === 'ok' ? charts(r, t) : []), [r, t]);
  const failed = p.error || r?.status === 'error';
  if (!failed && (!r || r.status === 'no_target' || r.status === 'not_configured')) {
    return null;
  }
  const { lines = [], total = 0 } = r ?? {};
  const windows = drawn[0]?.windows ?? [];
  const limited = drawn.some((c) => c.limit !== undefined && c.windows.some((w) => lastValue(w) !== undefined));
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
      {drawn.length > 0 && (
        <>
          <div className="chart-windows">
            {windows.map((w, i) => (
              <div key={w.start}>
                <p className="line">{windowTitle(windows, i, t)}</p>
                {drawn.map((c) => (
                  <ResourceChart key={c.name} c={c} i={i} r={r} />
                ))}
              </div>
            ))}
          </div>
          <ul className="legend">
            {lines.map((l, i) => (
              <li key={i}>
                <span className="swatch" style={{ borderColor: `var(--chart-${i + 1})` }} />
                {[`${l.pod} / ${l.container}`, r && ownLimits(r, i, t)].filter(Boolean).join(', ')}
              </li>
            ))}
            {limited && (
              <li>
                <span className="swatch threshold" />
                {t('resources.limit')}
              </li>
            )}
            {r?.firing && (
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

// ResourceChart is window i of c under its last value as text.
function ResourceChart({ c, i, r }: { c: Resource; i: number; r?: ResourcesResponse }) {
  const { t } = useTranslation();
  const w = c.windows[i];
  const last = w && lastValue(w);
  const value = last !== undefined && c.format(last, captionDigits);
  return (
    <figure>
      <figcaption className="line">
        <span>{t(`resources.${c.name}`)}</span>
        {value && (
          <strong>
            {c.limit === undefined ? value : t('resources.of', { value, limit: c.format(c.limit, captionDigits) })}
          </strong>
        )}
      </figcaption>
      {w && value ? (
        <Chart
          w={w}
          owned={w.series.length}
          threshold={c.limit}
          firing={r?.firing}
          format={c.format}
          height={120}
        />
      ) : (
        <p className="muted">{t(r?.failed?.includes(c.name) ? 'resources.failed' : 'resources.noData')}</p>
      )}
    </figure>
  );
}
