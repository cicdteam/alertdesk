// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Fragment, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link } from 'react-router';
import type { Alert, Silence } from '../api/types';
import { SeverityBadge, StatusBadge } from '../components/Badges';
import { CopyLink, ShareButton } from '../components/ShareButton';
import { LabelPair, Linkified } from '../components/Text';
import { appName, flapping, subject, titled } from '../lib/feed';
import { feedUrl } from '../lib/feedUrl';
import { formatTime, since } from '../lib/format';
import { plain } from '../lib/marks';
import { endText, shareAlertText } from '../lib/share';
import type { ClusterState } from '../lib/useClusterStates';
import { useTitle } from '../lib/useTitle';
import { useSession } from '../session';
import { ExtendButton } from '../silence/ExtendButton';
import { asListed, halves } from '../silence/pair';
import { RemoveSilence } from '../silence/RemoveSilence';
import { SilenceDialog } from '../silence/SilenceDialog';

export type TopProps = {
  alert: Alert;
  now: Date; // when the alert was fetched
  clusterState?: ClusterState;
  order: string[];
  silences: Silence[]; // the silences of silenced_by
  listed: Silence[]; // every one of the source: the other half of one may not mute the alert
  loading: boolean; // the silences of silenced_by are not listed yet
  onSilencesChanged: () => void; // a silence of the alert was made, extended or removed
};

type Dialog = { kind: 'new' } | { kind: 'extend' | 'remove'; silences: ReturnType<typeof halves> };

// Top is the head of the card: the path to it in the feed, its status, how
// long it fires or fired and whether it flaps, what fires where as the title
// (the browser tab takes a shorter one), its other parts each named, its
// silences and what to do with it. With the right, a silence is extended or
// removed, and an alert without one to show is silenced: silenced_by may name
// one that has ended since, or that its source fails to list.
export function Top({ alert: a, now, clusterState, order, silences, listed, loading, onSilencesChanged }: TopProps) {
  const { t } = useTranslation();
  const { me, settings } = useSession();
  const { can_silence } = me;
  const [dialog, setDialog] = useState<Dialog>();
  const close = () => setDialog(undefined);
  // A silenced alert has other buttons than one that is not: the one that had
  // the focus goes, and the focus to the first that comes, but not once it is
  // elsewhere on the page. The alert may come before the list of its silences,
  // or first as it was, with the button used still there.
  const top = useRef<HTMLElement>(null);
  const changed = useRef(false);
  const done = () => {
    changed.current = true;
    onSilencesChanged();
  };
  const waiting = a.silenced_by.length > 0 && silences.length === 0;
  useEffect(() => {
    if (!changed.current || waiting || top.current?.contains(document.activeElement)) {
      return;
    }
    changed.current = false;
    if (document.activeElement === document.body) {
      top.current?.querySelector<HTMLElement>('.line button:enabled')?.focus({ preventScroll: true });
    }
  }, [a, waiting]);
  const ns = a.labels.namespace;
  const app = appName(a.app, ns);
  const owner = a.labels.team || a.labels.owner;
  // What fires where, each part named: " | " between groups, " / " inside.
  const where: [string, string][] = [['cluster', a.cluster]];
  // The title names the app, or the node of an alert without one.
  if (!app && ns) {
    where.push(['namespace', ns]);
  }
  // Without a summary the alertname is the title already.
  const meta = a.annotations.summary ? [[['alert', a.alertname]], where] : [where];
  const about = subject(a, settings.reporter_containers);
  if (about && (app || about[0] !== 'node')) {
    meta.push([about]);
  }
  if (owner) {
    meta.push([['owner', owner]]);
  }
  useTitle(`${titled(a.alertname, a.app || a.node)}, ${a.cluster}`);
  const url = `${location.origin}/a/${a.id}`;
  return (
    <section className="top" ref={top}>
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
        <StatusBadge alert={a} cluster={clusterState} />
        <SeverityBadge severity={a.severity} order={order} />
        <span className="mono">
          {a.status === 'firing' ? since(a.starts_at, now) : endText(a, t, (iso) => formatTime(iso, now))}
        </span>
        <span className="mono muted">{t('card.started', { time: formatTime(a.starts_at, now) })}</span>
        {flapping(a) > 0 && <span className="badge notice">{t('feed.flap', { n: flapping(a) })}</span>}
      </div>
      <h1>{titled(plain(a.annotations.summary || a.alertname), app || a.node, a.app || a.node)}</h1>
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
      {silences.map((s) => (
        <div key={s.id} className="line">
          <span className="text">{t('card.silencedBy', { who: s.created_by, time: formatTime(s.ends_at, now) })}</span>
          {can_silence && (
            <>
              <ExtendButton
                silences={halves(s, listed)}
                now={now}
                onClick={() => setDialog({ kind: 'extend', silences: halves(s, listed) })}
              />
              <button type="button" onClick={() => setDialog({ kind: 'remove', silences: halves(s, listed) })}>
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
      <div className="line">
        {can_silence && !silences.length && !loading && (
          // A resolved alert may come back, but its silence is not the thing to do.
          <button
            type="button"
            className={a.status === 'firing' ? 'primary' : undefined}
            onClick={() => setDialog({ kind: 'new' })}
          >
            {t('feed.silence')}
          </button>
        )}
        <CopyLink make={() => url} />
        <ShareButton make={() => shareAlertText(a, url, t)} />
      </div>
      {dialog?.kind === 'new' && <SilenceDialog alert={a} onClose={close} onDone={done} />}
      {dialog?.kind === 'extend' && (
        <SilenceDialog extend={asListed(dialog.silences, listed)} onClose={close} onDone={done} />
      )}
      {dialog?.kind === 'remove' && <RemoveSilence silences={dialog.silences} onClose={close} onDone={done} />}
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
