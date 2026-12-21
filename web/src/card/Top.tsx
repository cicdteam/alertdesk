// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Fragment, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link } from 'react-router';
import type { Alert, ClusterRow, Silence } from '../api/types';
import { SeverityBadge, StatusBadge } from '../components/Badges';
import { CopyLink, ShareButton } from '../components/ShareButton';
import { LabelPair, Linkified } from '../components/Text';
import { appName } from '../lib/feed';
import { feedUrl } from '../lib/feedUrl';
import { formatDuration, formatTime } from '../lib/format';
import { shareAlertText } from '../lib/share';
import { useSession } from '../session';
import { RemoveSilence } from '../silence/RemoveSilence';
import { SilenceDialog } from '../silence/SilenceDialog';

export type TopProps = {
  alert: Alert;
  now: Date; // when the alert was fetched
  clusterState?: ClusterRow['state'];
  order: string[];
  silences: Silence[]; // the silences of silenced_by
  onSilencesChanged: () => void; // a silence of the alert was made, extended or removed
};

type Dialog = { kind: 'new' } | { kind: 'extend' | 'remove'; s: Silence };

// The labels of kube-state-metrics that name a workload, in the order the
// subtitle takes the first; card.meta words each by its kind.
const workloadLabels = ['deployment', 'statefulset', 'daemonset', 'job_name', 'horizontalpodautoscaler'];

// Top is the head of the card: the path to it in the feed, its status, how
// long it fires, its summary, where it fires with each part named, its
// silences and what to do with it: silence actions only with the right.
export function Top({ alert: a, now, clusterState, order, silences, onSilencesChanged }: TopProps) {
  const { t } = useTranslation();
  const { can_silence } = useSession().me;
  const [dialog, setDialog] = useState<Dialog>();
  const close = () => setDialog(undefined);
  const lasted = (a.ends_at ? Date.parse(a.ends_at) : now.getTime()) - Date.parse(a.starts_at);
  const ns = a.labels.namespace;
  const app = appName(a.app, ns);
  // A reporter's alert names its target in exported_pod, as targetLine reads it.
  const pod = a.labels.exported_pod || a.labels.pod;
  const owner = a.labels.team || a.labels.owner;
  // What fires where, each part named: " | " between groups, " / " inside.
  const where: [string, string][] = [['cluster', a.cluster]];
  if (app) {
    where.push(['app', app]);
  } else if (ns) {
    where.push(['namespace', ns]);
  }
  // Without a summary the alertname is the title already.
  const meta = a.annotations.summary ? [[['alert', a.alertname]], where] : [where];
  // Without a pod or a node the alert is about a workload, named by its kind.
  const workload = workloadLabels.find((k) => a.labels[k]);
  if (pod) {
    meta.push([['pod', pod]]);
  } else if (a.node) {
    meta.push([['node', a.node]]);
  } else if (workload) {
    meta.push([[workload, a.labels[workload] ?? '']]);
  }
  if (owner) {
    meta.push([['owner', owner]]);
  }
  const url = `${location.origin}/a/${a.id}`;
  return (
    <section className="top">
      <nav className="crumbs" aria-label={t('card.crumbs')}>
        <Link to="/alerts">{t('nav.alerts')}</Link> / <Link to={feedUrl({ cluster: a.cluster })}>{a.cluster}</Link>
        {app ? (
          <>
            {' / '}
            <Link to={feedUrl({ cluster: a.cluster, app: a.app, ...(ns && { labels: { namespace: ns } }) })}>
              {app}
            </Link>
          </>
        ) : (
          a.node && (
            <>
              {' / '}
              <Link to={feedUrl({ cluster: a.cluster, node: a.node })}>{a.node}</Link>
            </>
          )
        )}
      </nav>
      <div className="line">
        <StatusBadge alert={a} clusterState={clusterState} />
        <SeverityBadge severity={a.severity} order={order} />
        <span className="mono">
          {a.status === 'firing' ? formatDuration(lasted) : t('feed.lasted', { duration: formatDuration(lasted) })}
        </span>
        <span className="mono muted">{t('card.started', { time: formatTime(a.starts_at, now) })}</span>
      </div>
      <h1>{a.annotations.summary || a.alertname}</h1>
      <p className="meta">
        {meta.map((group, i) => (
          <Fragment key={i}>
            {i > 0 && ' | '}
            {group.map(([k, v], j) => (
              <Fragment key={k}>
                {j > 0 && ' / '}
                <span className="muted">{t(`card.meta.${k}`)}</span> <span className="mono">{v}</span>
              </Fragment>
            ))}
          </Fragment>
        ))}
      </p>
      <div className="line">
        {can_silence && (
          <button type="button" className="primary" onClick={() => setDialog({ kind: 'new' })}>
            {t('feed.silence')}
          </button>
        )}
        <CopyLink make={() => url} />
        <ShareButton make={() => shareAlertText(a, url, new Date(), t)} />
      </div>
      {silences.map((s) => (
        <div key={s.id} className="line">
          <span className="text">{t('card.silencedBy', { who: s.created_by, time: formatTime(s.ends_at, now) })}</span>
          {can_silence && (
            <>
              <button type="button" onClick={() => setDialog({ kind: 'extend', s })}>
                {t('silence.extend')}
              </button>
              <button type="button" onClick={() => setDialog({ kind: 'remove', s })}>
                {t('silence.remove')}
              </button>
            </>
          )}
          {s.comment && (
            <details>
              <summary>{t('silence.comment')}</summary>
              <Linkified text={s.comment} />
            </details>
          )}
        </div>
      ))}
      {dialog?.kind === 'remove' ? (
        <RemoveSilence silence={dialog.s} onClose={close} onDone={onSilencesChanged} />
      ) : (
        dialog && (
          <SilenceDialog
            alert={a}
            extend={dialog.kind === 'extend' ? dialog.s : undefined}
            onClose={close}
            onDone={onSilencesChanged}
          />
        )
      )}
      <details>
        <summary>{t('card.labels')}</summary>
        <ul className="labels">
          {Object.entries(a.labels).map(([k, v]) => (
            <li key={k}>
              <LabelPair name={k} value={v} />
            </li>
          ))}
        </ul>
      </details>
    </section>
  );
}
