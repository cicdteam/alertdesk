// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link, useParams, useSearchParams } from 'react-router';
import type { Alert, Context, SilencesResponse } from '../api/types';
import { Earlier } from '../card/Earlier';
import { Findings } from '../card/Findings';
import { GraphSection } from '../card/GraphSection';
import { LogsSection } from '../card/LogsSection';
import { Nearby } from '../card/Nearby';
import { ResourcesSection } from '../card/ResourcesSection';
import { SnapshotSection, type SnapshotLine } from '../card/SnapshotSection';
import { Top } from '../card/Top';
import { Freshness, LoadFailed } from '../components/Freshness';
import { allKey } from '../i18n';
import { own } from '../lib/feed';
import { feedUrl } from '../lib/feedUrl';
import { notStarted } from '../lib/findings';
import { useClusterStates } from '../lib/useClusterStates';
import { usePoll } from '../lib/usePoll';
import { useSession } from '../session';

// Card is the page of one alert, /a/<id>; ?more=N&upto=<time> tells that its
// chat link had N other firings, linked with the alert as the firings of its
// fingerprint started up to upto, when the link was resolved (an old link
// without upto: up to the card's first load). A link to another card starts
// the page over: nothing one alert's sections told carries over to the next.
export function Card() {
  const { id = '' } = useParams();
  return <CardBody key={id} id={id} />;
}

function CardBody({ id }: { id: string }) {
  const { t } = useTranslation();
  const [params] = useSearchParams();
  const more = Number(params.get('more')) || 0;
  // Fixed at mount: the time of a later poll would add firings more did not count.
  const [loadedAt] = useState(() => new Date());
  const upto = new Date(params.get('upto') ?? '');
  const startedTo = (Number.isNaN(upto.getTime()) ? loadedAt : upto).toISOString();
  const { settings } = useSession();
  const states = useClusterStates();
  const path = `/api/v1/alerts/${encodeURIComponent(id)}`;
  const alert = usePoll<Alert>(path, { until: (a) => a.status !== 'firing' });
  const a = alert.data;
  // The context waits for the alert, so that it too is fetched only once for
  // an alert that no longer fires.
  const ctx = usePoll<Context>(a ? `${path}/context` : null, { until: () => a?.status !== 'firing' });
  // The hash is not sent: it only has the silences listed at once when the alert
  // gets others, which the list before may not have.
  const sil = usePoll<SilencesResponse>(
    a?.silenced_by.length
      ? `/api/v1/silences?${new URLSearchParams({ source: a.source })}#${a.silenced_by.toSorted()}`
      : null,
    { until: () => a?.status !== 'firing' },
  );
  // What the sections below tell the findings.
  const [valueLine, setValueLine] = useState<string>();
  const [kibana, setKibana] = useState<string>();
  const [snapshot, setSnapshot] = useState<SnapshotLine>();
  // The summary of a snapshot comes with the alert: once another snapshot
  // lands, the findings would date the summary of the one before by it.
  const { reload } = alert;
  const summaryOf = a?.snapshot_id;
  useEffect(() => {
    if (snapshot?.id !== undefined && snapshot.id !== summaryOf) {
      reload();
    }
  }, [snapshot?.id, summaryOf, reload]);
  if (!a) {
    // Go answers 400 for an id that is not a number: no such alert either.
    if (alert.error?.ownStatus === 404 || alert.error?.ownStatus === 400) {
      return <p>{t('card.notFound')}</p>;
    }
    return alert.error ? <LoadFailed onRetry={alert.reload} /> : null;
  }
  const order = settings.severity_order;
  const now = alert.updatedAt ?? new Date();
  const state = states[a.cluster];
  const about = own(a.labels, settings.reporter_containers);
  const silences = sil.data?.silences.filter((s) => a.silenced_by.includes(s.id)) ?? [];
  return (
    <div className="card">
      <Freshness updatedAt={alert.updatedAt} offline={alert.offline} failed={!!alert.error} onRetry={alert.reload} />
      {more > 0 && (
        <p className="notice banner">
          {t('card.more', { count: more })}{' '}
          <Link
            to={feedUrl({
              source: a.source,
              fingerprint: a.fingerprint,
              started_to: startedTo,
              inhibited: true,
              silenced: true,
            })}
            data-count={more + 1}
          >
            {t(allKey('card.allCount', more + 1), { count: more + 1 })}
          </Link>
        </p>
      )}
      <Top
        alert={a}
        now={now}
        clusterState={state}
        order={order}
        silences={silences}
        listed={sil.data?.silences ?? []}
        loading={a.silenced_by.length > 0 && !sil.data && !sil.error}
        onSilencesChanged={() => {
          alert.reload();
          sil.reload();
        }}
      />
      <Findings
        alert={a}
        now={now}
        context={ctx.data}
        valueLine={valueLine}
        own={about}
        snapshot={snapshot}
        kibana={kibana}
      />
      {!ctx.data && ctx.error && <LoadFailed onRetry={ctx.reload} />}
      <GraphSection id={a.id} labels={a.labels} onValueLine={setValueLine} />
      <ResourcesSection
        id={a.id}
        pod={about.pod}
        waiting={notStarted(a.hint, { pods: snapshot?.pods, pod: about.pod })}
        pods={snapshot?.pods}
      />
      <SnapshotSection
        id={a.id}
        labels={a.labels}
        pod={about.pod}
        startsAt={a.starts_at}
        onSnapshot={setSnapshot}
      />
      <LogsSection id={a.id} onLink={setKibana} />
      {ctx.data && (
        <>
          <Earlier a={a} e={ctx.data.earlier} order={order} clusterState={state} />
          <Nearby cluster={a.cluster} c={ctx.data} order={order} clusterState={state} />
        </>
      )}
    </div>
  );
}
