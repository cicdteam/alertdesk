// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Fragment, useState, useSyncExternalStore } from 'react';
import { useTranslation } from 'react-i18next';
import { Link } from 'react-router';
import { ApiError, sendJSON } from '../api/client';
import type { ClusterRow, Dashboard as DashboardData, Row, RuleSource } from '../api/types';
import { SeverityBadge } from '../components/Badges';
import { Freshness, LoadFailed } from '../components/Freshness';
import { SilenceButton } from '../components/SilenceButton';
import { appName, titled } from '../lib/feed';
import { feedUrl } from '../lib/feedUrl';
import { formatTime, since } from '../lib/format';
import { hintParts, hintTitle } from '../lib/hint';
import { plain } from '../lib/marks';
import { useKept, useKeptScroll } from '../lib/useKept';
import { usePoll, type Poll } from '../lib/usePoll';
import { useTitle } from '../lib/useTitle';
import { useSession } from '../session';
import { SilenceById } from '../silence/SilenceById';

// nonZero lists the buckets of order, then "?", that count above zero.
function nonZero(counts: Record<string, number>, order: string[]): string[] {
  return [...order, '?'].filter((b) => (counts[b] ?? 0) > 0);
}

// SourceLink names a rule source that cannot be read by its cluster and
// address, says since when or else when it last failed, and leads to the
// rules of the cluster. In the tile of its cluster (inTile) the name goes
// without saying and the address is in the title: it would stretch the tile
// and with it the whole row.
function SourceLink({ s, at, inTile }: { s: RuleSource; at: Date; inTile?: boolean }) {
  const { t } = useTranslation();
  const source = s.url ? `${s.cluster} (${s.url})` : s.cluster;
  const key = inTile ? 'dashboard.unread' : 'dashboard.brokenSource';
  let text = t(key, { source });
  if (s.last_ok_at) {
    text = t(`${key}Since`, { source, time: formatTime(s.last_ok_at, at) });
  } else if (s.last_error_at) {
    text = t(`${key}Failed`, { source, time: formatTime(s.last_error_at, at) });
  }
  return (
    <Link to={`/rules?${new URLSearchParams({ cluster: s.cluster })}`} title={inTile ? s.url : undefined}>
      {text}
    </Link>
  );
}

// RefreshButton has the server poll the Alertmanagers of cluster at once and
// calls onRefreshed on its answer; it is off and spins meanwhile. A failure
// is said in the tile, not on the page, until the dashboard loads again (now,
// the dashboard's time, changes).
function RefreshButton({ cluster, now, onRefreshed }: { cluster: string; now: string; onRefreshed: () => void }) {
  const { t } = useTranslation();
  const [state, setState] = useState<'busy' | 'failed'>();
  const [seen, setSeen] = useState(now);
  if (seen !== now) {
    setSeen(now);
    if (state === 'failed') {
      setState(undefined);
    }
  }
  const label = t('dashboard.refresh', { cluster });
  const refresh = () => {
    setState('busy');
    sendJSON('POST', `/api/v1/clusters/${encodeURIComponent(cluster)}/refresh`).then(
      () => {
        setState(undefined);
        onRefreshed();
      },
      (e: unknown) => {
        if (!(e instanceof ApiError)) {
          throw e;
        }
        setState('failed');
      },
    );
  };
  return (
    <>
      <button
        type="button"
        className="refresh"
        aria-label={label}
        title={label}
        disabled={state === 'busy'}
        onClick={refresh}
      >
        {/* A circular arrow. */}
        <svg aria-hidden="true" width="16" height="16" viewBox="0 0 16 16">
          <path d="M13.5 8a5.5 5.5 0 1 1-1.6-3.9" fill="none" stroke="currentColor" strokeWidth="1.5" />
          <path d="M12.5 1v3.5H9" fill="none" stroke="currentColor" strokeWidth="1.5" />
        </svg>
      </button>
      {state === 'failed' && (
        <div role="alert" className="notice banner text">
          {t('freshness.failed')}
        </div>
      )}
    </>
  );
}

// heard reports whether the alerts of cluster c still come.
const heard = (c: ClusterRow) => c.state !== 'no_data' && c.state !== 'no_heartbeat';

// ClusterTile is the tile of one cluster, a link to its firing alerts as a
// whole: how many they are, their counts by severity, each a link to those
// in the feed, its state, its burst and the rule sources of the cluster that
// cannot be read, and its refresh in the top-right corner; now is the
// dashboard's time. The bar on top is grey while the cluster is not heard
// from, else the color of its worst firing severity, else ok.
function ClusterTile({
  c,
  order,
  now,
  sources,
  onRefreshed,
}: {
  c: ClusterRow;
  order: string[];
  now: string;
  sources: RuleSource[];
  onRefreshed: () => void;
}) {
  const { t } = useTranslation();
  const at = new Date(now);
  const sinceAt = (iso?: string) => (iso ? ` ${t('dashboard.since', { time: formatTime(iso, at) })}` : '');
  // Without data the stored counts are stale: no counts, never ok.
  const noData = c.state === 'no_data';
  const unheard = !heard(c);
  const firing = noData ? [] : nonZero(c.counts, order);
  const worst = firing[0];
  const total = firing.reduce((sum, b) => sum + (c.counts[b] ?? 0), 0);
  const { burst } = c;
  // What the first alert of the burst is about, then what it says.
  const first =
    burst &&
    titled(
      plain(burst.first_title),
      appName(burst.first_app, burst.first_namespace) || burst.first_node,
      burst.first_app || burst.first_node,
    );
  const bar = unheard ? 'state-gray' : worst ? `sev-${worst === '?' ? 'unknown' : worst}` : 'state-ok';
  return (
    <li className="panel tile">
      <div className={`tile-bar ${bar}`} />
      <Link className="name" to={feedUrl({ cluster: c.name, status: 'firing' })}>
        {c.name}
      </Link>
      {/* A zero is good news only from a cluster that is heard from. */}
      {(worst || !unheard) && (
        <div className={`total ${worst ? `worst-${worst === '?' ? 'unknown' : worst}` : 'none'}`}>
          <b>{total}</b> {t('dashboard.alerts', { count: total })}
        </div>
      )}
      {firing.length > 0 && (
        <div className="line">
          {firing.map((b) => (
            // data-count is the number of alerts the link leads to, read by e2e/crawl.spec.ts.
            <Link key={b} to={feedUrl({ cluster: c.name, status: 'firing', severity: [b] })} data-count={c.counts[b]}>
              <SeverityBadge severity={b} order={order} count={c.counts[b]} />
            </Link>
          ))}
        </div>
      )}
      <RefreshButton cluster={c.name} now={now} onRefreshed={onRefreshed} />
      {unheard && (
        <div className="text">
          <b>{t(noData ? 'dashboard.noData' : 'dashboard.noHeartbeat')}</b>
          {sinceAt(c.since) + (c.reason ? `: ${c.reason}` : '')}
        </div>
      )}
      {!noData && (c.silenced > 0 || c.inhibited > 0) && (
        <div>
          {/* The feed shows them among the others, so no data-count. */}
          {c.silenced > 0 && (
            <Link className="muted" to={feedUrl({ cluster: c.name, status: 'firing', silenced: true })}>
              {t('dashboard.silenced', { count: c.silenced })}
            </Link>
          )}
          {c.silenced > 0 && c.inhibited > 0 && ', '}
          {c.inhibited > 0 && (
            <Link className="muted" to={feedUrl({ cluster: c.name, status: 'firing', inhibited: true })}>
              {t('dashboard.inhibited', { count: c.inhibited })}
            </Link>
          )}
        </div>
      )}
      {c.burst && (
        <div className="muted">
          {/* data-count is the number of alerts the link leads to, read by e2e/crawl.spec.ts. */}
          {t('dashboard.burstLast')}{' '}
          <Link
            to={feedUrl({ cluster: c.name, status: 'firing', started_from: c.burst.since, started_to: c.burst.until })}
            data-count={c.burst.count}
            title={t('dashboard.burstTitle')}
          >
            {t('dashboard.burst', { time: formatTime(c.burst.since, at), count: c.burst.count })}
          </Link>
          <br />
          {t('dashboard.burstFirst')} <Link to={`/a/${c.burst.first_id}`}>{first}</Link>
        </div>
      )}
      {sources.map((s) => (
        <div key={s.origin}>
          <SourceLink s={s} at={at} inTile />
        </div>
      ))}
    </li>
  );
}

// shownRows is how many rows a firing table shows before one asks for more,
// foldedRows how many a folding table may hold and still start open.
const shownRows = 15;
const foldedRows = 5;

// FiringTable lists firing rows under title, unless there are none: the
// first shownRows, the rest behind a button. With folds, a table of more than
// foldedRows starts closed, its title telling its rows by severity. A row
// links its object (app or node) and each of its alertnames to their alerts
// in the feed, and offers Silence to a user with the right: of the whole
// deployment when the snapshot found one, else by the preset of its object
// when it holds one alertname (with more the preset would silence only one
// of them). The dialog stays open when its row goes away;
// onSilenced is called once it created a silence.
export function FiringTable({
  name,
  rows,
  order,
  now,
  folds,
  onSilenced,
}: {
  name: 'apps' | 'infra' | 'chronic';
  rows: Row[];
  order: string[];
  now: string;
  folds?: boolean;
  onSilenced?: () => void;
}) {
  const { t } = useTranslation();
  const { can_silence } = useSession().me;
  const [silencing, setSilencing] = useState<{ id: number; preset: 'app' | 'deployment' | 'node' }>();
  const title = t(`dashboard.${name}`);
  const [all, setAll] = useKept(`${name}: all`, false);
  const [unfolded, setUnfolded] = useKept(`${name}: unfolded`, false);
  const at = new Date(now);
  const more = rows.length - shownRows;
  const bySeverity: Record<string, number> = {};
  for (const r of rows) {
    bySeverity[r.severity] = (bySeverity[r.severity] ?? 0) + 1;
  }
  const severities = nonZero(bySeverity, order);
  const table = (
    <>
      <div className="scroll">
      {/* The roles keep the table to screen readers when the phone
          layout changes its display (WebKit drops it otherwise). */}
      <table className="t firing" role="table">
        <thead role="rowgroup">
          <tr role="row">
            <th scope="col" role="columnheader">
              {t('dashboard.col.object')}
            </th>
            <th scope="col" role="columnheader">
              {t('dashboard.col.cluster')}
            </th>
            <th scope="col" role="columnheader">
              {t('dashboard.col.severity')}
            </th>
            <th scope="col" role="columnheader">
              {t('dashboard.col.alerts')}
            </th>
            <th scope="col" role="columnheader">
              {t('dashboard.col.since')}
            </th>
            <th scope="col" role="columnheader">
              {t('dashboard.col.reason')}
            </th>
            <th scope="col" role="columnheader" aria-label={t('dashboard.col.action')} />
          </tr>
        </thead>
        <tbody role="rowgroup">
          {(all ? rows : rows.slice(0, shownRows)).map((r) => {
            const object = appName(r.app, r.namespace) || r.node;
            const by = r.app
              ? { app: r.app, ...(r.namespace && { labels: { namespace: r.namespace } }) }
              : r.node
                ? { node: r.node }
                : {};
            // The app preset matches the namespace too: an app without one has none.
            const preset = r.app ? (r.namespace ? ('app' as const) : undefined) : r.node ? ('node' as const) : undefined;
            const [only] = r.alertnames.length === 1 ? r.alertnames : [];
            const silence = r.deployment
              ? { preset: 'deployment' as const, label: t('dashboard.silenceDeployment', { name: r.deployment }) }
              : only && preset && { preset, label: t('dashboard.silenceRow', { alertname: only.name, object }) };
            return (
              <tr key={r.alert_id} role="row">
                <th scope="row" role="rowheader">
                  {object ? (
                    <Link to={feedUrl({ cluster: r.cluster, ...by, status: 'firing' })}>{object}</Link>
                  ) : (r.nodes ?? 0) > 1 ? (
                    t('dashboard.onNodes', { count: r.nodes })
                  ) : (
                    t('dashboard.wholeCluster')
                  )}
                </th>
                <td role="cell">{r.cluster}</td>
                <td className="severity" role="cell">
                  <SeverityBadge severity={r.severity} order={order} />
                </td>
                <td className="names" role="cell">
                  {r.alertnames.map((n, i) => (
                    <Fragment key={n.name}>
                      {i > 0 && ', '}
                      <Link to={feedUrl({ cluster: r.cluster, ...by, alertname: n.name, status: 'firing' })}>
                        {n.name}
                      </Link>
                      {n.count > 1 && ` x${n.count}`}
                    </Fragment>
                  ))}
                </td>
                <td className="since mono" role="cell">
                  <span>{formatTime(r.since, at)}</span> <span>{`(${since(r.since, at)})`}</span>
                </td>
                <td className="hint muted" role="cell" title={hintTitle(r.hint, t)}>
                  {hintParts(r.hint, r.since, t).join(' | ')}
                </td>
                <td className="act" role="cell">
                  {can_silence && silence && (
                    <SilenceButton
                      label={silence.label}
                      onClick={() => setSilencing({ id: r.alert_id, preset: silence.preset })}
                    />
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      </div>
      {more > 0 && (
        <button type="button" className="more" aria-expanded={all} onClick={() => setAll(!all)}>
          {all ? t('text.less') : t('dashboard.moreRows', { count: more })}
        </button>
      )}
    </>
  );
  return (
    <>
      {rows.length > 0 &&
        (folds && rows.length > foldedRows ? (
          <details open={unfolded} onToggle={(e) => setUnfolded(e.currentTarget.open)}>
            <summary>
              <h3>{title}</h3> {t('dashboard.objects', { count: rows.length })}{' '}
              {/* Counts of objects, not of alerts as in the tiles: one severity needs none. */}
              {severities.map((b) => (
                <Fragment key={b}>
                  <SeverityBadge severity={b} order={order} count={severities.length > 1 ? bySeverity[b] : undefined} />{' '}
                </Fragment>
              ))}
            </summary>
            {table}
          </details>
        ) : (
          <>
            <h3>{title}</h3>
            {table}
          </>
        ))}
      {silencing && (
        <SilenceById
          id={silencing.id}
          preset={silencing.preset}
          onClose={() => setSilencing(undefined)}
          onDone={onSilenced}
        />
      )}
    </>
  );
}

// tabCount is how many alerts fire, for the tab: over the clusters whose
// counts are not stale, with a "?" for those not heard from. Empty for none.
function tabCount(clusters: ClusterRow[]): string {
  const total = clusters
    .filter((c) => c.state !== 'no_data')
    .flatMap((c) => Object.values(c.counts))
    .reduce((sum, n) => sum + n, 0);
  return [total || '', clusters.every(heard) ? '' : '?'].filter(Boolean).join('+');
}

// subscribeHidden calls back when the page is hidden or shown.
function subscribeHidden(cb: () => void): () => void {
  document.addEventListener('visibilitychange', cb);
  return () => document.removeEventListener('visibilitychange', cb);
}

// Dashboard is the home page: what fires now, by cluster, app and node.
export function Dashboard() {
  const { t } = useTranslation();
  const { settings } = useSession();
  const poll = usePoll<DashboardData>('/api/v1/dashboard');
  const { error, offline, reload } = poll;
  // Back shows the last answer until the next one.
  const [{ data, updatedAt }, setAnswer] = useKept<Pick<Poll<DashboardData>, 'data' | 'updatedAt'>>('answer', {});
  if (poll.data && poll.data !== data) {
    setAnswer({ data: poll.data, updatedAt: poll.updatedAt });
  }
  useKeptScroll();
  // A hidden page is not updated, and its tab is all one sees of it: its
  // count, zero too, says of when it is.
  const hidden = useSyncExternalStore(subscribeHidden, () => document.hidden);
  const count = data && tabCount(data.clusters);
  const asOf = updatedAt && (hidden || error) ? formatTime(updatedAt.toISOString()) : undefined;
  const shown = asOf ? t('graph.at', { value: count || 0, time: asOf }) : count;
  useTitle(shown && `(${shown}) alertdesk`);
  if (!data) {
    return error ? <LoadFailed onRetry={reload} /> : null;
  }
  const order = settings.severity_order;
  const resolved = nonZero(data.resolved_12h, order);
  const at = new Date(data.now);
  const tiled = new Set(data.clusters.map((c) => c.name));
  // The same app may be noisy in two clusters: then each row names its own.
  const manyClusters = new Set(data.noisy_24h.map((n) => n.cluster)).size > 1;
  return (
    <div className="dashboard">
      <h1 className="sr-only">{t('nav.dashboard')}</h1>
      <Freshness updatedAt={updatedAt} offline={offline} failed={!!error} onRetry={reload} />
      {data.truncated && <p className="notice banner">{t('dashboard.truncated')}</p>}
      {data.broken_rules > 0 && (
        <p className="notice banner">
          {/* data-count is the number of rules the link leads to, read by e2e/crawl.spec.ts. */}
          <Link to="/rules?broken=1" data-count={data.broken_rules}>
            {t('dashboard.brokenRules', { count: data.broken_rules })}
          </Link>
        </p>
      )}
      {/* A source of a cluster no longer configured has no tile to go to. */}
      {data.broken_rule_sources
        .filter((s) => !tiled.has(s.cluster))
        .map((s) => (
          <p key={`${s.cluster}/${s.origin}`} className="notice banner">
            <SourceLink s={s} at={at} />
          </p>
        ))}
      <ul className="tiles">
        {data.clusters.map((c) => (
          <ClusterTile
            key={c.name}
            c={c}
            order={order}
            now={data.now}
            sources={data.broken_rule_sources.filter((s) => s.cluster === c.name)}
            onRefreshed={reload}
          />
        ))}
      </ul>
      <section className="panel firing-now">
        <div className="panel-head">
          <h2>{t('dashboard.firing')}</h2>
          <Link to={feedUrl({ status: 'firing' })}>{t('dashboard.allInFeed')}</Link>
        </div>
        {/* A silenced row leaves the table at once, not at the next poll. */}
        <FiringTable name="apps" rows={data.apps} order={order} now={data.now} onSilenced={reload} />
        <FiringTable name="infra" rows={data.infra} order={order} now={data.now} onSilenced={reload} />
        <FiringTable
          name="chronic"
          rows={data.chronic}
          order={order}
          now={data.now}
          folds
          onSilenced={reload}
        />
        {data.apps.length + data.infra.length + data.chronic.length === 0 && (
          <p className="muted">
            {t(data.clusters.every(heard) ? 'dashboard.nothingFiring' : 'dashboard.nothingFiringHeard')}
          </p>
        )}
      </section>
      {resolved.length > 0 && (
        <p>
          {t('dashboard.resolved')}{' '}
          {resolved.map((b, i) => (
            <Fragment key={b}>
              {i > 0 && ', '}
              {/* data-count is the number of alerts the link leads to, read by e2e/crawl.spec.ts. */}
              <Link
                to={feedUrl({ status: 'resolved', range: '12h', severity: [b] })}
                data-count={data.resolved_12h[b]}
              >
                {`${data.resolved_12h[b]} ${b}`}
              </Link>
            </Fragment>
          ))}
        </p>
      )}
      {data.noisy_24h.length > 0 && (
        <p>
          {t('dashboard.noisy')}{' '}
          {data.noisy_24h.map((n, i) => (
            <Fragment key={i}>
              {i > 0 && ', '}
              {/* The same app name in another namespace is another app. */}
              <Link
                to={feedUrl({
                  cluster: n.cluster,
                  ...(n.app
                    ? { app: n.app, ...(n.namespace && { labels: { namespace: n.namespace } }) }
                    : { alertname: n.alertname }),
                  range: '24h',
                })}
                title={n.cluster}
              >
                {appName(n.app, n.namespace) || n.alertname}
                {`${manyClusters ? ` (${n.cluster})` : ''} ${n.count}`}
              </Link>
            </Fragment>
          ))}
        </p>
      )}
    </div>
  );
}
