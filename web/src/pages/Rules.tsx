// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useTranslation } from 'react-i18next';
import { Link, useSearchParams } from 'react-router';
import type { RuleSource, RuleView, RulesResponse } from '../api/types';
import { Freshness, LoadFailed } from '../components/Freshness';
import { Clamp } from '../components/Text';
import { feedUrl } from '../lib/feedUrl';
import { formatDuration, formatTime } from '../lib/format';
import { usePoll } from '../lib/usePoll';
import { useTitle } from '../lib/useTitle';
import { useSession } from '../session';

const states = ['firing', 'pending', 'inactive'];

// failing tells a rule whose evaluation fails.
const failing = (r: RuleView) => r.health === 'err' || !!r.last_error;

// problem tells a rule that is not known to be healthy or has no severity
// or runbook.
const problem = (r: RuleView) => r.health !== 'ok' || failing(r) || r.no_severity || r.no_runbook;

// broken tells a source whose last read failed: its error stays after a
// later read succeeds.
const broken = (s: RuleSource) =>
  !!s.last_error && !(Date.parse(s.last_ok_at ?? '') > Date.parse(s.last_error_at ?? ''));

function RuleRow({ r, now }: { r: RuleView; now: Date }) {
  const { t } = useTranslation();
  const { settings } = useSession();
  const name = <b>{r.name}</b>;
  // Ingest never stores an unstored alertname: its feed would be empty.
  const linked = r.active_count > 0 && !settings.unstored_alertnames?.includes(r.name);
  return (
    <li>
      <p className="line">
        {linked ? (
          <Link to={feedUrl({ cluster: r.cluster, alertname: r.name, status: 'firing' })}>{name}</Link>
        ) : (
          name
        )}
        <span>{r.cluster}</span>
        <span className="muted text">{r.group}</span>
        <span className={`badge ${r.state === 'firing' ? 'status-firing' : 'status-muted'}`}>
          {t(`rules.state.${r.state}`, { defaultValue: r.state })}
        </span>
        {r.active_count > 0 && <span>{t('rules.active', { count: r.active_count })}</span>}
        <span className={`badge ${failing(r) ? 'status-firing' : r.health === 'ok' ? 'state-ok' : 'status-muted'}`}>
          {t(`rules.health.${failing(r) ? 'err' : r.health}`, { defaultValue: r.health })}
        </span>
        {r.for_seconds > 0 && <span>{t('rules.for', { duration: formatDuration(r.for_seconds * 1000) })}</span>}
        {r.no_severity && <span className="badge notice">{t('rules.noSeverity')}</span>}
        {r.no_runbook && <span className="badge notice">{t('rules.noRunbook')}</span>}
        {r.last_evaluation && (
          <span className="muted">{t('rules.evaluated', { time: formatTime(r.last_evaluation, now) })}</span>
        )}
      </p>
      {r.last_error && <p className="notice banner text">{r.last_error}</p>}
      <Clamp lines={3}>
        <code className="text">{r.expr}</code>
      </Clamp>
    </li>
  );
}

// Rules lists the alerting rules of every cluster, or of ?cluster=, failing
// ones first, filtered here by ?q=, ?state=, ?problems=1 and ?broken=1 (only
// the failing ones, where the dashboard's banner leads).
export function Rules() {
  const { t } = useTranslation();
  useTitle(`${t('nav.rules')} - alertdesk`);
  const [params, setParams] = useSearchParams();
  const cluster = params.get('cluster') ?? '';
  const q = params.get('q') ?? '';
  const state = params.get('state') ?? '';
  const problems = params.get('problems') === '1';
  const failingOnly = params.get('broken') === '1';
  const { data, error, updatedAt, offline, reload } = usePoll<RulesResponse>(
    `/api/v1/rules${cluster ? `?${new URLSearchParams({ cluster })}` : ''}`,
    { intervalMs: 60_000 },
  );
  const now = updatedAt ?? new Date();
  const set = (k: string, v: string) => {
    const p = new URLSearchParams(params);
    if (v) {
      p.set(k, v);
    } else {
      p.delete(k);
    }
    setParams(p, { replace: true });
  };
  // Empty while another cluster loads: the heading and the filters stay,
  // and keep the focus.
  const rules = data?.rules ?? [];
  const sources = data?.sources ?? [];
  const clusters = [cluster, ...sources.map((s) => s.cluster), ...rules.map((r) => r.cluster)];
  const needle = q.toLowerCase();
  const rows = rules
    .filter(
      (r) =>
        (!needle || [r.name, r.group, r.expr].some((s) => s.toLowerCase().includes(needle))) &&
        (!state || r.state === state) &&
        (!problems || problem(r)) &&
        (!failingOnly || failing(r)),
    )
    .sort((a, b) => Number(failing(b)) - Number(failing(a)) || a.name.localeCompare(b.name));
  return (
    <div className="rules">
      <h1>{t('nav.rules')}</h1>
      <Freshness updatedAt={updatedAt} offline={offline} failed={!!error} onRetry={reload} />
      {sources
        .filter((s) => (!cluster || s.cluster === cluster) && broken(s))
        .map((s) => (
          <p key={`${s.cluster}/${s.origin}`} role="alert" className="notice banner text">
            {s.last_ok_at
              ? t('rules.sourceErrorSince', {
                  cluster: s.cluster,
                  origin: s.origin,
                  error: s.last_error,
                  time: formatTime(s.last_ok_at, now),
                })
              : t('rules.sourceError', { cluster: s.cluster, origin: s.origin, error: s.last_error })}
          </p>
        ))}
      <p className="line">
        <label>
          {t('feed.cluster')}{' '}
          <select value={cluster} onChange={(e) => set('cluster', e.target.value)}>
            <option value="">{t('feed.all')}</option>
            {[...new Set(clusters)]
              .filter(Boolean)
              .sort()
              .map((c) => (
                <option key={c} value={c}>
                  {c}
                </option>
              ))}
          </select>
        </label>
        <label>
          {t('feed.search')} <input type="search" value={q} onChange={(e) => set('q', e.target.value)} />
        </label>
        <label>
          {t('rules.stateLabel')}{' '}
          <select value={state} onChange={(e) => set('state', e.target.value)}>
            <option value="">{t('feed.all')}</option>
            {states.map((s) => (
              <option key={s} value={s}>
                {t(`rules.state.${s}`)}
              </option>
            ))}
          </select>
        </label>
        <label>
          <input type="checkbox" checked={problems} onChange={(e) => set('problems', e.target.checked ? '1' : '')} />{' '}
          {t('rules.problems')}
        </label>
        <label>
          <input type="checkbox" checked={failingOnly} onChange={(e) => set('broken', e.target.checked ? '1' : '')} />{' '}
          {t('rules.broken')}
        </label>
      </p>
      {!data ? (
        error && <LoadFailed onRetry={reload} />
      ) : rows.length > 0 ? (
        <ul className="rule-list">
          {rows.map((r) => (
            // A group may hold one name more than once, with other labels.
            <RuleRow key={JSON.stringify([r.cluster, r.origin, r.group, r.name, r.labels, r.expr])} r={r} now={now} />
          ))}
        </ul>
      ) : (
        <p className="muted">{t('rules.empty')}</p>
      )}
    </div>
  );
}
