// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Fragment } from 'react';
import { useTranslation } from 'react-i18next';
import { Link } from 'react-router';
import type { Alert, Context, LogView, PodsView, SnapshotStatus } from '../api/types';
import { Clamp, ExtLink, Linkified } from '../components/Text';
import { findings, logTail } from '../lib/findings';
import { formatDuration, formatTime } from '../lib/format';
import { crashParts } from '../lib/hint';
import { LogText } from './LogText';

// The snapshot statuses of an alert that has none.
const notTaken: SnapshotStatus[] = ['received_resolved', 'suppressed', 'skipped'];

// Findings is what the card leads with: the facts of the alert as rows, the
// value of its rule when the graph has it, its description, the end of the
// log of its snapshot and where to go next. Facts the card does not have are
// left out.
export function Findings({
  alert: a,
  context: c,
  valueLine,
  logs,
  pods,
  takenAt,
  kibana,
}: {
  alert: Alert;
  context?: Context; // absent until it loads
  valueLine?: string; // the last value against the threshold, from the graph
  logs?: LogView[]; // of the snapshot
  pods?: PodsView; // of the snapshot
  takenAt?: string; // when the snapshot was taken
  kibana?: string; // the logs link
}) {
  const { t } = useTranslation();
  const rows = [
    ...(valueLine ? [{ key: 'value', label: t('findings.label.value'), text: valueLine }] : []),
    ...findings(a, c, t, pods, takenAt),
    // The top says how long it lasted; the times are here, so a resolved
    // alert without a snapshot still has facts.
    ...(a.ends_at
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
      ? [{ key: 'snapshot', label: t('findings.label.snapshot'), text: t(`findings.snapshot.${a.snapshot_status}`) }]
      : []),
  ];
  const summary = a.annotations.summary;
  // The summary is the title already.
  const text = a.annotations.description !== summary && a.annotations.description;
  // What waits to start has no log: one of a healthy neighbor would mislead.
  const found = logTail(logs, a.labels, t);
  const tail = found && !found.own && a.hint?.waiting && !crashParts(a.hint, t).length ? undefined : found;
  return (
    <section className="panel findings">
      <h2>{t('findings.title')}</h2>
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
          <LogText text={tail.lines.join('\n')} />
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
