// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useEffect } from 'react';
import { useTranslation } from 'react-i18next';
import type { AccessResult, LogsResponse, LogsResult } from '../api/types';
import { ExtLink } from '../components/Text';
import { formatTime } from '../lib/format';
import { usePoll } from '../lib/usePoll';
import { Section } from './Section';

// useClock formats the time of a log line, to the second.
function useClock(): (iso: string) => string {
  const { i18n } = useTranslation();
  const f = new Intl.DateTimeFormat(i18n.language, {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
  });
  return (iso) => f.format(new Date(iso));
}

// Query discloses the query sent to Elasticsearch.
function Query({ request }: { request: unknown }) {
  const { t } = useTranslation();
  if (request == null) {
    return null;
  }
  return (
    <details>
      <summary>{t('logs.query')}</summary>
      <pre className="text">{JSON.stringify(request, null, 2)}</pre>
    </details>
  );
}

// Count tells how many of the matching lines are shown.
function Count({ shown, total, exact, notes }: { shown: number; total: number; exact: boolean; notes: string[] }) {
  const { t } = useTranslation();
  if (!shown) {
    return null;
  }
  const count = t(exact ? 'logs.count' : 'logs.countAtLeast', { n: shown, total });
  return <p className="muted">{[count, ...notes].join(' | ')}</p>;
}

function AppLogs({ l }: { l: LogsResult }) {
  const { t } = useTranslation();
  const clock = useClock();
  return (
    <>
      {l.partial && <p>{t('logs.partial')}</p>}
      {l.lines.length > 0 ? (
        <ol className="loglines">
          {l.lines.map((x, i) => (
            <li key={i}>
              <span className="muted">{[clock(x.time), x.level, x.pod].filter(Boolean).join(' ')}</span>{' '}
              <span className="text">{x.message}</span>
            </li>
          ))}
        </ol>
      ) : (
        !l.partial && (
          <p className="muted">
            {l.last_seen ? t('logs.lastSeen', { time: formatTime(l.last_seen) }) : t('logs.empty')}
          </p>
        )
      )}
      <Count
        shown={l.lines.length}
        total={l.total}
        exact={l.total_exact}
        notes={[l.level_filtered && t('logs.levelFiltered'), l.truncated && t('logs.truncated')].filter(
          (n) => typeof n === 'string',
        )}
      />
      <Query request={l.request} />
    </>
  );
}

function AccessLogs({ a, error }: { a?: AccessResult; error?: string }) {
  const { t } = useTranslation();
  const clock = useClock();
  const statuses = Object.entries(a?.upstream_statuses ?? {}).toSorted(([, x], [, y]) => y - x);
  return (
    <>
      <h3>{t('logs.access')}</h3>
      {error && <p className="text">{t('logs.accessFailed', { error })}</p>}
      {a?.partial && <p>{t('logs.partial')}</p>}
      {statuses.length > 0 && (
        <p>{t('logs.upstream', { statuses: statuses.map(([s, n]) => `${s} x${n}`).join(', ') })}</p>
      )}
      {a && (
        <>
          <ol className="loglines">
            {a.lines.map((x, i) => (
              <li key={i}>
                <span className="muted">
                  {[
                    clock(x.time),
                    x.status,
                    x.upstream_status && t('logs.upstreamLine', { status: x.upstream_status }),
                    x.upstream_addr,
                  ]
                    .filter(Boolean)
                    .join(' ')}
                </span>{' '}
                <span className="text">{x.request}</span>
              </li>
            ))}
          </ol>
          <Count shown={a.lines.length} total={a.total} exact={a.total_exact} notes={[]} />
          <Query request={a.request} />
          {a.link && <ExtLink href={a.link}>{t('logs.kibanaAccess')}</ExtLink>}
        </>
      )}
    </>
  );
}

// LogsSection shows the logs from Elasticsearch around the alert's start,
// asking every 5 s while they wait for the snapshot, and nothing when logs
// are not configured. It reports the Kibana link through onLink whatever
// the logs say.
export function LogsSection({ id, onLink }: { id: number; onLink: (url: string | undefined) => void }) {
  const { t } = useTranslation();
  const p = usePoll<LogsResponse>(`/api/v1/alerts/${id}/logs`, {
    intervalMs: 5000,
    until: (r) => r.status !== 'pending',
  });
  const r = p.data;
  const link = r?.logs?.link;
  useEffect(() => {
    onLink(link);
  }, [link, onLink]);
  if (r?.status === 'not_configured') {
    return null;
  }
  const found = r?.status === 'ok' || r?.status === 'error';
  return (
    <Section
      title={t('logs.title')}
      state={r?.status === 'error' || (!r && p.error) ? 'error' : r ? 'ready' : 'loading'}
      error={r ? r.reason : t('poll.failed')}
      onRetry={p.reload}
    >
      {r?.status === 'pending' && <p className="muted">{t('logs.pending')}</p>}
      {r?.status === 'no_target' && <p className="muted">{t('logs.noTarget')}</p>}
      {found && (
        <p className="line">
          {r.window && <span>{t('logs.window', { from: formatTime(r.window.from), to: formatTime(r.window.to) })}</span>}
          {r.target && (
            <span className="text">
              {t('logs.target', {
                namespace: r.target.namespace,
                pods: r.target.pods.join(', '),
                from: t(`logs.from.${r.target.from}`),
              })}
            </span>
          )}
        </p>
      )}
      {found && r.logs_error && <p className="text">{t('logs.failed', { error: r.logs_error })}</p>}
      {/* Without a target the logs hold only the link. */}
      {found && r.target && !r.logs_error && r.logs && <AppLogs l={r.logs} />}
      {link && <ExtLink href={link}>{t('logs.kibana')}</ExtLink>}
      {found && (r.access || r.access_error) && <AccessLogs a={r.access} error={r.access_error} />}
    </Section>
  );
}
