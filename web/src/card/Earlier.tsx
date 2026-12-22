// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useTranslation } from 'react-i18next';
import { Link } from 'react-router';
import type { Alert, ClusterRow, Earlier as EarlierData } from '../api/types';
import { allKey } from '../i18n';
import { type FeedFilters, feedUrl } from '../lib/feedUrl';
import { usualFrom } from '../lib/findings';
import { formatDuration } from '../lib/format';
import { BriefRow } from './Nearby';

// Earlier is the history of alert a: its earlier firings summed up, linked
// in the feed and the last ones listed, or that it never fired before.
export function Earlier({
  a,
  e,
  order,
  clusterState,
}: {
  a: Alert;
  e: EarlierData;
  order: string[];
  clusterState?: ClusterRow['state'];
}) {
  const { t } = useTranslation();
  const sum = [
    t('card.times', { count: e.count }),
    ...(e.median_seconds && e.count >= usualFrom ? [t('card.usually', { duration: formatDuration(e.median_seconds * 1000) })] : []),
    t('card.selfResolved', { count: e.self_resolved }),
  ];
  // Matched as the store's earlierWhere: the app in its namespace, else the
  // node, else the alert itself; started before it, in any state.
  const ns = a.labels.namespace;
  const by: FeedFilters = a.app
    ? { app: a.app, labels: ns ? { namespace: ns } : undefined }
    : a.node
      ? { node: a.node }
      : { fingerprint: a.fingerprint };
  const all = feedUrl({
    cluster: a.cluster,
    alertname: a.alertname,
    ...by,
    started_to: e.started_to,
    inhibited: true,
    silenced: true,
  });
  return (
    <section className="panel">
      <h2>
        {a.app
          ? t('card.earlierTitleApp', { app: ns ? `${ns}/${a.app}` : a.app })
          : a.node
            ? t('card.earlierTitleNode', { node: a.node })
            : t('card.earlierTitle')}
      </h2>
      <p>
        {e.count ? (
          <>
            {sum.join(', ')},{' '}
            <Link to={all} data-count={e.count}>
              {t(allKey('card.allCount', e.count), { count: e.count })}
            </Link>
          </>
        ) : (
          t('card.never')
        )}
      </p>
      {e.last.length > 0 && (
        <ul className="rows">
          {e.last.map((b) => (
            <BriefRow key={b.id} b={b} order={order} clusterState={clusterState} />
          ))}
        </ul>
      )}
    </section>
  );
}
