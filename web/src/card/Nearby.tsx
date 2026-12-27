// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Fragment, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link } from 'react-router';
import type { Brief, Context } from '../api/types';
import { SeverityBadge, StatusBadge } from '../components/Badges';
import { allKey } from '../i18n';
import { appName } from '../lib/feed';
import { feedUrl } from '../lib/feedUrl';
import { formatTime } from '../lib/format';
import { hintParts, hintTitle } from '../lib/hint';
import { plain } from '../lib/marks';
import type { ClusterState } from '../lib/useClusterStates';

// BriefRow is one alert of a list on the card, a link to its card: six
// cells, an empty one where it has no object or hint, so that the cells
// after it keep their columns.
export function BriefRow({
  b,
  order,
  clusterState,
}: {
  b: Brief;
  order: string[];
  clusterState?: ClusterState;
}) {
  const { t } = useTranslation();
  const hint = hintParts(b.hint, b.starts_at, t).join(' | ');
  return (
    <li>
      <Link className="row" to={`/a/${b.id}`}>
        <span>{formatTime(b.starts_at)}</span>
        <SeverityBadge severity={b.severity} order={order} />
        <span className="status">
          <StatusBadge alert={b} cluster={clusterState} />
        </span>
        <b>{plain(b.title)}</b>
        <span>{appName(b.app, b.namespace) || b.node}</span>
        <span className="muted" title={hintTitle(b.hint, t)}>
          {hint}
        </span>
      </Link>
    </li>
  );
}

// Nearby lists the alerts of cluster whose condition started within 15
// minutes of this one's, in the order of c (earliest first), folded, and
// links what started in that window as the API counted it: in cluster in
// any state, in each other cluster inhibited ones aside. Its title, with the
// count, stays out of the fold: heading navigation reaches it. The toggle
// says what a click does: show N, or hide. With nothing nearby there is
// nothing to fold: one line says so.
export function Nearby({
  cluster,
  c,
  order,
  clusterState,
}: {
  cluster: string;
  c: Context;
  order: string[];
  clusterState?: ClusterState;
}) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  // The window as the API gave it: a Date would drop its microseconds.
  const started = { started_from: c.nearby_from, started_to: c.nearby_to };
  // With nothing nearby the window holds at most the alert itself: no link.
  const windowLink = c.nearby.length > 0 && c.started_here > 0 && (
    <Link to={feedUrl({ cluster, ...started, inhibited: true, silenced: true })} data-count={c.started_here}>
      {t(allKey('card.window', c.started_here), {
        count: c.started_here,
        cluster,
        from: formatTime(c.nearby_from),
        // to on the day of from: HH:MM alone
        to: formatTime(c.nearby_to, new Date(c.nearby_from)),
      })}
    </Link>
  );
  const others = c.other_clusters.length > 0 && (
    <span>
      {t('card.otherClusters')}{' '}
      {c.other_clusters.map((o, i) => (
        <Fragment key={o.cluster}>
          {i > 0 && ', '}
          <Link to={feedUrl({ cluster: o.cluster, ...started, silenced: true })} data-count={o.count}>
            {o.cluster} {o.count}
          </Link>
        </Fragment>
      ))}
    </span>
  );
  // now = the time itself: always HH:MM, without a date
  const daily = c.daily_at && <span>{t('card.daily', { time: formatTime(c.daily_at, new Date(c.daily_at)) })}</span>;
  const line = (windowLink || others || daily) && (
    <p className="line">
      {windowLink}
      {others}
      {daily}
    </p>
  );
  return (
    <section className="panel nearby">
      <h2>{t('card.nearbyTitle', { count: c.nearby.length })}</h2>
      {c.nearby.length ? (
        <details open={open} onToggle={(e) => setOpen(e.currentTarget.open)}>
          <summary>{open ? t('card.nearbyHide') : t('card.nearbyShow', { count: c.nearby.length })}</summary>
          <ul className="rows">
            {c.nearby.map((b) => (
              <BriefRow key={b.id} b={b} order={order} clusterState={clusterState} />
            ))}
          </ul>
          {line}
        </details>
      ) : (
        <>
          <p className="muted">{t('card.nothingNearby')}</p>
          {line}
        </>
      )}
    </section>
  );
}
