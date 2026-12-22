// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useSearchParams } from 'react-router';
import type { Silence, SilencesResponse, SourceStatus } from '../api/types';
import { Freshness, LoadFailed } from '../components/Freshness';
import { Clamp, Linkified } from '../components/Text';
import { formatDuration, formatTime } from '../lib/format';
import { usePoll } from '../lib/usePoll';
import { useTitle } from '../lib/useTitle';
import { useSession } from '../session';
import { Chips } from '../silence/Matchers';
import { halves } from '../silence/pair';
import { RemoveSilence } from '../silence/RemoveSilence';

// SilenceRow is a silence; a user with the right may remove it.
function SilenceRow({ s, now, onRemove }: { s: Silence; now: Date; onRemove: () => void }) {
  const { t } = useTranslation();
  const { can_silence } = useSession().me;
  return (
    <li className="silence">
      <Chips matchers={s.matchers} />
      <p className="line">
        <span className="text">{t('silences.by', { who: s.created_by })}</span>
        {s.state === 'pending' && <span className="badge notice">{t('silences.pending')}</span>}
        <span>{t('silences.starts', { time: formatTime(s.starts_at, now) })}</span>
        <span>
          {t('silences.ends', {
            time: formatTime(s.ends_at, now),
            left: formatDuration(Date.parse(s.ends_at) - now.getTime()),
          })}
        </span>
        <span className="muted">{s.source}</span>
        {can_silence && (
          <button type="button" onClick={onRemove}>
            {t('silence.remove')}
          </button>
        )}
      </p>
      {s.comment && (
        <Clamp lines={2}>
          <Linkified text={s.comment} />
        </Clamp>
      )}
    </li>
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

// Silences lists the silences of every source, or of ?source=, ending
// soonest first (the order of the answer), with the silences long enough to
// switch a rule off apart.
export function Silences() {
  const { t } = useTranslation();
  useTitle(`${t('nav.silences')} - alertdesk`);
  const [params, setParams] = useSearchParams();
  const source = params.get('source') ?? '';
  const { data, error, updatedAt, offline, reload } = usePoll<SilencesResponse>(
    `/api/v1/silences${source ? `?${new URLSearchParams({ source })}` : ''}`,
  );
  // The configured sources, once: the filter offers one with no silences too.
  const configured = usePoll<SourceStatus[]>('/api/v1/sources', { until: () => true }).data ?? [];
  const [removing, setRemoving] = useState<Silence[]>();
  const now = updatedAt ?? new Date();
  // Empty while another source loads: the heading and the filter stay, and
  // keep the focus.
  const silences = data?.silences ?? [];
  const errors = data?.errors ?? [];
  const sources = [
    ...new Set([
      source,
      ...configured.map((s) => s.source),
      ...silences.map((s) => s.source),
      ...errors.map((e) => e.source),
    ]),
  ]
    .filter(Boolean)
    .sort();
  const row = (s: Silence) => (
    <SilenceRow key={`${s.source}/${s.id}`} s={s} now={now} onRemove={() => setRemoving(halves(s, silences))} />
  );
  const active = silences.filter((s) => !s.rule_disabled);
  const off = silences.filter((s) => s.rule_disabled);
  return (
    <div className="silences">
      <h1>{t('nav.silences')}</h1>
      <Freshness updatedAt={updatedAt} offline={offline} failed={!!error} onRetry={reload} />
      {errors.map((e) => (
        <p key={e.source} role="alert" className="notice banner text">
          {`${e.source}: ${failure(e, t)}`}
        </p>
      ))}
      <p className="line">
        <label>
          {t('silences.source')}{' '}
          <select
            value={source}
            onChange={(e) => setParams(e.target.value ? { source: e.target.value } : {}, { replace: true })}
          >
            <option value="">{t('feed.all')}</option>
            {sources.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
        </label>
      </p>
      {!data ? (
        error && <LoadFailed onRetry={reload} />
      ) : (
        <>
          <h2>{t('silences.active')}</h2>
          {active.length > 0 ? (
            <ul className="silence-list">{active.map(row)}</ul>
          ) : (
            // A source that failed may have some.
            errors.length === 0 && <p className="muted">{t('silences.none')}</p>
          )}
          {off.length > 0 && (
            <details>
              <summary>{t('silences.ruleOff', { n: off.length })}</summary>
              <ul className="silence-list">{off.map(row)}</ul>
            </details>
          )}
        </>
      )}
      {removing && <RemoveSilence silences={removing} onClose={() => setRemoving(undefined)} onDone={reload} />}
    </div>
  );
}
