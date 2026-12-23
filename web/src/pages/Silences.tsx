// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import { Fragment, useEffect, useId, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link, useSearchParams } from 'react-router';
import type { Silence, SilencesResponse, SourceStatus } from '../api/types';
import { Freshness, LoadFailed } from '../components/Freshness';
import { Clamp, Linkified } from '../components/Text';
import { feedUrl } from '../lib/feedUrl';
import { formatDuration, formatTime } from '../lib/format';
import { usePoll } from '../lib/usePoll';
import { useTitle } from '../lib/useTitle';
import { useSession } from '../session';
import { Chips } from '../silence/Matchers';
import { asListed, earliestEnd, halves, longestSilence } from '../silence/pair';
import { RemoveSilence } from '../silence/RemoveSilence';
import { SilenceDialog } from '../silence/SilenceDialog';
import { titledRows, type Title } from '../silence/title';

// Row is one silence, or the two of a deployment as halves has them.
type Row = ReturnType<typeof halves>;

type Action = 'extend' | 'remove';

const yearMs = 365.25 * 86_400_000;

// remaining is ms as formatDuration tells it, from a year on in years alone,
// rounded down to two digits: "22 years", "1.5 years".
function remaining(ms: number, lang: string): string {
  if (ms < yearMs) {
    return formatDuration(ms);
  }
  return new Intl.NumberFormat(lang, {
    style: 'unit',
    unit: 'year',
    unitDisplay: 'long',
    maximumSignificantDigits: 2,
    roundingMode: 'floor',
  })
    .format(ms / yearMs)
    .replace(' ', '\u00a0');
}

// EndCell tells how long row still mutes and until when, or when it starts.
// Of the two silences of a deployment it is the end of the first to end, and
// that of the other too when that is a minute or more later.
function EndCell({ row: [s, pods], now }: { row: Row; now: Date }) {
  const { t, i18n } = useTranslation();
  const end = (x: Silence) => Date.parse(x.ends_at);
  const [first, last] = pods && end(pods) < end(s) ? [pods, s] : [s, pods];
  const time = (iso: string) => ({ time: formatTime(iso, now) });
  const today = new Date(s.starts_at).toDateString() === now.toDateString();
  return (
    <td className="end" role="cell">
      <b>
        {s.state === 'pending'
          ? t(today ? 'silences.startsToday' : 'silences.starts', time(s.starts_at))
          : t('silences.left', { time: remaining(end(first) - now.getTime(), i18n.language) })}
      </b>
      <div className="muted">{t('silences.until', time(first.ends_at))}</div>
      {last && end(last) - end(first) >= 60_000 && (
        <div className="muted">
          {t(last === pods ? 'silences.podsUntil' : 'silences.deploymentUntil', time(last.ends_at))}
        </div>
      )}
    </td>
  );
}

// Muted tells how many alerts row mutes now, with a link to exactly these,
// and nothing when the server does not know.
function Muted({ row }: { row: Row }) {
  const { t } = useTranslation();
  const [{ source, muted }] = row;
  if (muted === undefined) {
    return null;
  }
  return (
    <span className="muting">
      {muted ? (
        <Link to={feedUrl({ source, silence: row.map((s) => s.id), status: 'firing', silenced: true })}>
          {t('silences.muted', { count: muted })}
        </Link>
      ) : (
        <span className="muted">{t('silences.mutesNothing')}</span>
      )}
    </span>
  );
}

// SilenceRow is a row of SilenceTable; a user with the right may remove it, and
// extend it once it has started and while it can still end later.
function SilenceRow({
  row,
  title,
  now,
  onAct,
}: {
  row: Row;
  title: Title;
  now: Date;
  onAct: (action: Action) => void;
}) {
  const { t } = useTranslation();
  const { me, settings } = useSession();
  const [s, pods] = row;
  const { before, name, after } = title;
  const where = s.cluster || s.source;
  // An update starts at once: one that has not started would mute from now.
  const extendable =
    s.state !== 'pending' && earliestEnd(row, now.getTime()) <= now.getTime() + longestSilence(settings);
  const actions: Action[] = extendable ? ['extend', 'remove'] : ['remove'];
  return (
    <tr role="row" data-ids={row.map((x) => x.id).join(' ')}>
      <td role="cell">
        <span className="cluster">{where}</span>
        {!s.cluster && (
          <>
            {' '}
            <span className="muted">{t('silences.source')}</span>
          </>
        )}
      </td>
      <th scope="row" role="rowheader">
        <Clamp lines={5}>
          <span className="title">
            {before}
            <span className="mono">{name}</span>
            {after}
          </span>
        </Clamp>
        <Muted row={row} />
        <details>
          <summary>{t('silences.conditions', { n: row.reduce((n, x) => n + x.matchers.length, 0) })}</summary>
          {row.map((x) => (
            <Fragment key={x.id}>
              {pods && <p className="muted">{t(x === pods ? 'silences.ofPods' : 'silences.ofDeployment')}</p>}
              <Chips matchers={x.matchers} />
            </Fragment>
          ))}
        </details>
      </th>
      <td role="cell" data-label={t('silence.comment')}>
        {/* A comment without a letter or a digit, such as "-", says nothing. */}
        {/[\p{L}\p{N}]/u.test(s.comment) ? (
          <Clamp lines={3}>
            <Linkified text={s.comment} />
          </Clamp>
        ) : (
          <span className="muted">{t('silences.noComment')}</span>
        )}
      </td>
      <td className="author" role="cell" data-label={t('silences.author')}>
        <div>
          <span>{s.created_by}</span>
          {s.state !== 'pending' && (
            <>
              {' '}
              <span className="muted">{formatTime(s.starts_at, now)}</span>
            </>
          )}
        </div>
      </td>
      <EndCell row={row} now={now} />
      {me.can_silence && (
        <td role="cell">
          <div className="actions">
            {actions.map((action) => (
              <button
                key={action}
                type="button"
                aria-label={t(`silences.${action}`, { what: before + name + after, where, who: s.created_by })}
                onClick={() => onAct(action)}
              >
                {t(`silence.${action}`)}
              </button>
            ))}
          </div>
        </td>
      )}
    </tr>
  );
}

// SilenceTable is a table of rows, under title when it has one. The roles
// keep it a table to screen readers when the phone layout changes its display.
function SilenceTable({
  title,
  rows,
  now,
  onAct,
}: {
  title?: string;
  rows: { row: Row; title: Title }[];
  now: Date;
  onAct: (action: Action, row: Row) => void;
}) {
  const { t } = useTranslation();
  const { can_silence } = useSession().me;
  const id = useId();
  const columns = ['dashboard.col.cluster', 'silences.what', 'silence.comment', 'silences.author', 'silences.end'];
  return (
    <section>
      {title && <h2 id={id}>{title}</h2>}
      <table
        className="t silence-table"
        role="table"
        aria-labelledby={title && id}
        aria-label={title ? undefined : t('nav.silences')}
      >
        <thead role="rowgroup">
          <tr role="row">
            {columns.map((c) => (
              <th key={c} scope="col" role="columnheader">
                {t(c)}
              </th>
            ))}
            {can_silence && <th scope="col" role="columnheader" aria-label={t('dashboard.col.action')} />}
          </tr>
        </thead>
        <tbody role="rowgroup">
          {rows.map(({ row, title }) => (
            <SilenceRow
              key={`${row[0].source}/${row[0].id}`}
              row={row}
              title={title}
              now={now}
              onAct={(action) => onAct(action, row)}
            />
          ))}
        </tbody>
      </table>
    </section>
  );
}

// failure words why the silences of a source are missing: what Alertmanager
// answered, that it refused, that no peer of it answered, else only that the
// request failed.
function failure(e: SilencesResponse['errors'][number], t: TFunction): string {
  switch (e.error) {
    case 'alertmanager':
      return e.detail || t('silence.amRefused');
    case 'alertmanager_unavailable':
      return t('silence.unavailable');
  }
  return t('silence.failed');
}

// Silences lists the silences of every source, or of ?cluster=, ending
// soonest first (the order of the answer), the two of a deployment as one,
// with the ones long enough to switch a rule off apart. A silence not limited
// to one cluster of its source is one of the silences of each of them.
export function Silences() {
  const { t } = useTranslation();
  const { settings } = useSession();
  useTitle(`${t('nav.silences')} - alertdesk`);
  const [params, setParams] = useSearchParams();
  const cluster = params.get('cluster') ?? '';
  const { data, error, updatedAt, offline, reload } = usePoll<SilencesResponse>('/api/v1/silences');
  // The configured sources, once: their clusters show without silences too.
  const sources = usePoll<SourceStatus[]>('/api/v1/sources', { until: () => true }).data ?? [];
  const [acting, setActing] = useState<{ action: Action; row: Row }>();
  const close = () => setActing(undefined);
  const act = (action: Action, row: Row) => setActing({ action, row });
  // A silence extended has a new id, so its row is a new one, and one removed
  // has none: the button that had the focus is gone with the old row. The
  // focus goes to the new row, else to the page.
  const changed = useRef<{ id?: string }>(undefined);
  const done = (id?: string) => {
    changed.current = { id };
    reload();
  };
  useEffect(() => {
    if (changed.current && document.activeElement === document.body) {
      const button = document.querySelector<HTMLElement>(`[data-ids~="${changed.current.id}"] .actions button`);
      if (button) {
        button.focus();
      } else {
        document.getElementById('main')?.focus({ preventScroll: true });
      }
    }
    changed.current = undefined;
  }, [data]);
  const now = updatedAt ?? new Date();
  const silences = data?.silences ?? [];
  const errors = data?.errors ?? [];
  const halved = silences
    .map((s) => halves(s, silences))
    // Both halves lead to one row: it stands where the first of them does.
    .filter((row, i) => row.every((s) => silences.indexOf(s) >= i));
  // Of all rows, so that a title does not change with the cluster chosen.
  const rows = titledRows(halved, settings, t);
  const clusters = [
    ...new Set([cluster, ...sources.flatMap((s) => s.clusters ?? []), ...silences.map((s) => s.cluster ?? '')]),
  ]
    .filter(Boolean)
    .sort();
  // A source may have alerts of cluster c ('' for any) unless known not to.
  const covers = (source: string, c: string) =>
    !c || (sources.find((s) => s.source === source)?.clusters?.includes(c) ?? true);
  const rowsOf = (c: string) => rows.filter(({ row: [s] }) => (c && s.cluster ? s.cluster === c : covers(s.source, c)));
  // A source that failed may have more: "2+?", or "?" for none known.
  const partial = (c: string) => errors.some((e) => covers(e.source, c));
  const count = (c: string) => {
    const n = rowsOf(c).length;
    return partial(c) ? (n ? `${n}+?` : '?') : n;
  };
  const shown = rowsOf(cluster);
  const off = shown.filter(({ row }) => row.every((s) => s.rule_disabled));
  const active = shown.filter((r) => !off.includes(r));
  return (
    <div className="silences">
      <div className="line">
        <h1>{t('nav.silences')}</h1>
        {shown.length > 0 && !partial(cluster) && <span>{t('silences.count', { count: shown.length })}</span>}
        <Freshness updatedAt={updatedAt} offline={offline} failed={!!error} onRetry={reload} />
      </div>
      {errors.map((e) => (
        <p key={e.source} role="alert" className="notice banner text">
          {`${e.source}: ${failure(e, t)}`}
        </p>
      ))}
      <div className="clusters" role="group" aria-label={t('feed.cluster')}>
        {['', ...clusters].map((c) => (
          <button
            key={c}
            type="button"
            aria-pressed={c === cluster}
            onClick={() => setParams(c ? { cluster: c } : {}, { replace: true })}
          >
            {c || t('silences.allClusters')}
            {data && (
              <>
                {' '}
                <span className="muted">{count(c)}</span>
              </>
            )}
          </button>
        ))}
      </div>
      {!data && error && <LoadFailed onRetry={reload} />}
      {active.length > 0 && <SilenceTable rows={active} now={now} onAct={act} />}
      {off.length > 0 && (
        <SilenceTable title={t('silences.ruleOff')} rows={off} now={now} onAct={act} />
      )}
      {data && shown.length === 0 && !partial(cluster) && <p className="muted">{t('silences.none')}</p>}
      {acting?.action === 'extend' && (
        <SilenceDialog extend={asListed(acting.row, silences)} onClose={close} onDone={done} />
      )}
      {acting?.action === 'remove' && <RemoveSilence silences={acting.row} onClose={close} onDone={() => done()} />}
    </div>
  );
}
