// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Fragment } from 'react';
import { useTranslation } from 'react-i18next';
import { Link } from 'react-router';
import type { Alert, Context, SnapshotStatus } from '../api/types';
import { Clamp, ExtLink, Linkified } from '../components/Text';
import { endKnown } from '../lib/feed';
import { findings, fromSnapshot, logTail, waits } from '../lib/findings';
import { formatDuration, formatTime, since } from '../lib/format';
import { reasonText } from '../lib/reasons';
import type { SnapshotLine } from './SnapshotSection';

// The snapshot statuses of an alert that has none.
const notTaken: SnapshotStatus[] = ['received_resolved', 'suppressed', 'skipped'];

// Findings is what the card leads with: the facts of the alert as rows, the
// value of its rule when the graph has it, its description, the end of the
// log of its snapshot and where to go next. Under its title it says of when
// the snapshot is that some of them come from: what counts there, such as the
// restarts, went on since. Facts the card does not have are left out.
export function Findings({
  alert: a,
  now,
  context: c,
  valueLine,
  own,
  snapshot: { logs, pods, takenAt } = {},
  kibana,
}: {
  alert: Alert;
  now: Date; // when the alert was fetched
  context?: Context; // absent until it loads
  valueLine?: string; // the last value against the threshold, from the graph
  own: { pod?: string; container?: string }; // what the alert is about
  snapshot?: SnapshotLine; // absent until it loads
  kibana?: string; // the logs link
}) {
  const { t } = useTranslation();
  const snap = { pods, pod: own.pod };
  const facts = findings(a, c, t, snap);
  // Snapshots off for its target are one reason to skip it, the summary has it.
  const skipped = a.snapshot_status === 'skipped' ? a.hint?.no_target : undefined;
  const why = skipped ? reasonText(skipped, t) : undefined;
  const rows = [
    ...(valueLine ? [{ key: 'value', label: t('findings.label.value'), text: valueLine }] : []),
    ...facts,
    // The top says how long it lasted; the times are here, so a resolved
    // alert without a snapshot still has facts.
    ...(a.ends_at && endKnown(a)
      ? [
          {
            key: 'fired',
            label: t('findings.label.fired'),
            text: t('findings.fired', {
              duration: formatDuration(Date.parse(a.ends_at) - Date.parse(a.starts_at)),
              from: formatTime(a.starts_at),
              to: formatTime(a.ends_at),
            }),
          },
        ]
      : []),
    ...(notTaken.includes(a.snapshot_status)
      ? [
          {
            key: 'snapshot',
            label: t('findings.label.snapshot'),
            text:
              why && !why.raw
                ? t('findings.snapshot.why', { reason: why.text })
                : t(`findings.snapshot.${a.snapshot_status}`),
          },
        ]
      : []),
  ];
  const summary = a.annotations.summary;
  // The summary is the title already.
  const text = a.annotations.description !== summary && a.annotations.description;
  // What waits to start has no log: one of a healthy neighbor would mislead.
  const found = logTail(logs, own, t);
  const tail = found?.own || !waits(a.hint, snap) ? found : undefined;
  const taken = takenAt && (tail || fromSnapshot(facts)) ? formatTime(takenAt, now) : undefined;
  return (
    <section className="panel findings">
      <h2>{t('findings.title')}</h2>
      {takenAt && taken && (
        <p className="muted">
          {/* A resolved alert is no longer asked for: how long ago would freeze. */}
          {a.status === 'firing'
            ? t('findings.asOfAgo', { time: taken, ago: since(takenAt, now) })
            : t('findings.asOf', { time: taken })}
        </p>
      )}
      {rows.length > 0 && (
        <dl className="facts">
          {rows.map((r) => (
            <Fragment key={r.key}>
              <dt>{r.label}</dt>
              <dd>{r.text}</dd>
            </Fragment>
          ))}
        </dl>
      )}
      {text && (
        <Clamp lines={3}>
          <Linkified text={text} />
        </Clamp>
      )}
      {tail && (
        <figure className="tail">
          <figcaption className="line">
            <span>{tail.title}</span>
            {/* The logs block of the snapshot below. */}
            <a href="#snapshot-logs">{t('findings.wholeLog')}</a>
          </figcaption>
          <pre className="log">{tail.lines.join('\n')}</pre>
        </figure>
      )}
      <p className="line">
        {/* A link the alert lacks is left out; one that is not http(s) stays as text. */}
        {(['runbook', 'grafana', 'generator'] as const)
          .filter((k) => c?.links[k])
          .map((k) => (
            <span key={k}>
              <ExtLink href={c?.links[k]}>{t(`card.${k}`)}</ExtLink>
            </span>
          ))}
        {kibana && <ExtLink href={kibana}>{t('card.kibana')}</ExtLink>}
        <Link to={`/rules?${new URLSearchParams({ cluster: a.cluster, q: a.alertname })}`}>{t('card.rule')}</Link>
      </p>
    </section>
  );
}
