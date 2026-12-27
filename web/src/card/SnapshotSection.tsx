// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useEffect, useState, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { ApiError, sendJSON } from '../api/client';
import type { Document, LogView, Part, PodsView, SnapshotResponse, SnapshotStatus } from '../api/types';
import { formatTime } from '../lib/format';
import { mayFindTarget, noTargetText, reasonText, targetLine } from '../lib/reasons';
import { usePoll } from '../lib/usePoll';
import { Events, NodePart, Owner, Pods, Services, SnapshotLog } from './snapshot/Parts';
import { Section } from './Section';

// These say why no snapshot was taken.
const notTaken: SnapshotStatus[] = ['received_resolved', 'suppressed', 'skipped'];
const retryable: SnapshotStatus[] = ['partial', 'failed', 'no_target'];
// These looked at the cluster: the time they did is worth telling.
const looked: SnapshotStatus[] = ['ok', 'partial', 'no_target'];

// PartView shows one part of the document under its heading. One that failed
// says why, and then shows what was read before that, if anything. A skipped part does not apply to the target (every part starts
// skipped), so it is left out.
function PartView<T>({
  name,
  part,
  children,
}: {
  name: 'pods' | 'node' | 'services' | 'events' | 'owner' | 'logs';
  part: Part<T>;
  children: (data: T) => ReactNode;
}) {
  const { t } = useTranslation();
  if (part.status === 'skipped') {
    return null;
  }
  // An error without words is left to the title.
  const error = part.error ? reasonText(part.error, t) : undefined;
  return (
    <>
      {/* The findings link the logs by this id, the tables are named by it. */}
      <h3 id={`snapshot-${name}`}>{t(`snapshot.parts.${name}`)}</h3>
      {part.status !== 'ok' && (
        <p className="text" title={error?.raw}>
          {[
            t(`snapshot.missing.${name}`),
            part.status !== 'error' && reasonText(part.status, t).text,
            !error?.raw && error?.text,
          ]
            .filter(Boolean)
            .join(': ')}
        </p>
      )}
      {part.data !== undefined
        ? children(part.data)
        : part.status === 'ok' && <p className="muted">{t('snapshot.none')}</p>}
    </>
  );
}

// DocumentView is the stored snapshot of an alert with labels, about pod if
// about one: what it looked at, then its parts.
function DocumentView({ d, labels, pod }: { d: Document; labels: Record<string, string>; pod?: string }) {
  const { t } = useTranslation();
  const tg = d.target;
  const reason = tg.no_target ? noTargetText(tg.no_target, t) : undefined;
  const target = [
    targetLine(tg, d.owner.data, labels, pod, t),
    reason?.text,
    tg.node && t(tg.node_via ? 'snapshot.nodeVia' : 'snapshot.node', { node: tg.node, via: tg.node_via }),
    tg.original_pod_gone && t('snapshot.podGone'),
  ].filter(Boolean);
  const rp = tg.reporter;
  return (
    <>
      {target.length > 0 && (
        <p className="text" title={reason?.raw}>
          {target.join(' | ')}
        </p>
      )}
      {rp && (
        <p className="text">
          {t('snapshot.reporter', {
            pod: `${rp.namespace}/${rp.pod}`,
            ready: t(rp.ready ? 'snapshot.ready' : 'snapshot.notReady'),
            restarts: rp.restarts,
          })}
        </p>
      )}
      <PartView name="pods" part={d.pods}>
        {(v) => <Pods v={v} />}
      </PartView>
      <PartView name="node" part={d.node}>
        {(v) => <NodePart v={v} />}
      </PartView>
      <PartView name="services" part={d.services}>
        {(v) => <Services v={v} />}
      </PartView>
      <PartView name="events" part={d.events}>
        {(v) => <Events v={v} />}
      </PartView>
      <PartView name="owner" part={d.owner}>
        {(v) => <Owner v={v} />}
      </PartView>
      <PartView name="logs" part={d.logs}>
        {(v) => v.map((l) => <SnapshotLog key={`${l.pod}/${l.container}/${l.previous}`} l={l} />)}
      </PartView>
    </>
  );
}

// SnapshotLine is what the findings of the card take from the snapshot: its
// logs, its pods and when it was taken, each absent while none are stored,
// and its id, which tells whether the alert's summary is of it.
export type SnapshotLine = { id?: number; logs?: LogView[]; pods?: PodsView; takenAt?: string };

// SnapshotSection shows the Kubernetes snapshot of the alert, asking every
// 5 s while it is queued, with a button to take it again when it is
// incomplete and another try may tell more. It tells a snapshot an earlier firing took, and why none was
// taken without its empty document. It reports the snapshot it shows
// through onSnapshot.
export function SnapshotSection({
  id,
  labels,
  pod,
  startsAt,
  onSnapshot,
}: {
  id: number;
  labels: Record<string, string>; // of the alert
  pod?: string; // that the alert is about
  startsAt: string; // of the alert
  onSnapshot: (s: SnapshotLine | undefined) => void;
}) {
  const { t } = useTranslation();
  const path = `/api/v1/alerts/${id}/snapshot`;
  const p = usePoll<SnapshotResponse>(path, { intervalMs: 5000, until: (s) => s.status !== 'pending' });
  const [retry, setRetry] = useState<'sending' | 'failed'>();
  // What was shown when the snapshot was last asked for again.
  const [before, setBefore] = useState<SnapshotResponse>();
  const s = p.data;
  // The server keeps a good snapshot when the new one failed: another answer
  // with the same one, and nothing queued.
  const kept = !!before?.snapshot && s !== before && s?.status !== 'pending' && s?.snapshot?.id === before.snapshot.id;
  // A snapshot taken again shows the stored one until the new one lands.
  const logs = s?.snapshot?.data.logs.data;
  // A pods part read in part could miss the pod of the alert.
  const podsPart = s?.snapshot?.data.pods;
  const pods = podsPart?.status === 'ok' ? podsPart.data : undefined;
  const takenAt = s?.snapshot?.taken_at;
  const taken = s?.snapshot?.id;
  useEffect(() => {
    onSnapshot(takenAt ? { id: taken, logs, pods, takenAt } : undefined);
  }, [taken, logs, pods, takenAt, onSnapshot]);
  const { reload } = p;
  const again = () => {
    setRetry('sending');
    sendJSON('POST', path).then(
      () => {
        setRetry(undefined);
        setBefore(s);
        reload();
      },
      (e: unknown) => {
        if (!(e instanceof ApiError)) {
          throw e;
        }
        // 409: it is queued already, which asking again shows.
        setRetry(e.status === 409 ? undefined : 'failed');
        setBefore(e.status === 409 ? s : undefined);
        reload();
      },
    );
  };
  const d = s?.snapshot?.data;
  // A skipped snapshot stores a document with nothing in it but, at times,
  // why it had no target: said in words, raw in the title. One without
  // words for it keeps the general text.
  const noTarget = s?.status === 'skipped' ? d?.target.no_target : undefined;
  const why = noTarget ? reasonText(noTarget, t) : undefined;
  return (
    <Section
      title={t('snapshot.title')}
      state={s ? 'ready' : p.error ? 'error' : 'loading'}
      error={t('poll.failed')}
      onRetry={reload}
    >
      {s?.status === 'pending' && <p className="muted">{t('snapshot.queued', { n: s.queue_position })}</p>}
      {s && notTaken.includes(s.status) && (
        <p title={noTarget}>
          {why && !why.raw ? t('snapshot.notTakenWhy', { reason: why.text }) : t(`snapshot.notTaken.${s.status}`)}
        </p>
      )}
      {s?.snapshot && looked.includes(s.snapshot.status) && (
        <p className="muted">
          {[
            t('snapshot.taken', { time: formatTime(s.snapshot.taken_at, undefined, true) }),
            Date.parse(s.snapshot.taken_at) < Date.parse(startsAt) && t('snapshot.takenBefore'),
          ]
            .filter(Boolean)
            .join(', ')}
        </p>
      )}
      {s && retryable.includes(s.status) && (s.status !== 'no_target' || mayFindTarget(d?.target.no_target)) && (
        <p className="line">
          <button type="button" disabled={retry === 'sending'} onClick={again}>
            {t('snapshot.retry')}
          </button>
          {retry === 'failed' ? (
            <span>{t('snapshot.retryFailed')}</span>
          ) : (
            kept && <span>{t('snapshot.kept')}</span>
          )}
        </p>
      )}
      {s && d && !notTaken.includes(s.status) && <DocumentView d={d} labels={labels} pod={pod} />}
    </Section>
  );
}
