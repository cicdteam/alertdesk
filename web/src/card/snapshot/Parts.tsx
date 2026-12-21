// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// The parts of a snapshot document, each shown when it was read.

import { useLayoutEffect, useRef } from 'react';
import { Trans, useTranslation } from 'react-i18next';
import type { Condition, Container, EventGroup, LogView, NodeView, OwnerView, PodsView, ServiceView } from '../../api/types';
import { formatTime } from '../../lib/format';
import { reasonText } from '../../lib/reasons';

// podCols are the columns of the pods table.
const podCols = ['pod', 'phase', 'node', 'container', 'state', 'restarts', 'lastRun', 'limits'];

// ContainerCells are one container of a problem pod: its state, restarts,
// how its last run ended, and its limits.
function ContainerCells({ c }: { c?: Container }) {
  const { t } = useTranslation();
  const lt = c?.last_terminated;
  return (
    <>
      <td>{c?.name}</td>
      <td className="msg">
        {c &&
          [
            [c.state, c.state_reason].filter(Boolean).join(' '),
            t(c.ready ? 'snapshot.ready' : 'snapshot.notReady'),
            c.state_message,
          ]
            .filter(Boolean)
            .join(', ')}
      </td>
      <td>{c?.restart_count}</td>
      <td>
        {lt &&
          [lt.reason, t('hint.exit', { code: lt.exit_code }), lt.finished_at && formatTime(lt.finished_at)]
            .filter(Boolean)
            .join(', ')}
      </td>
      <td>
        {Object.entries(c?.limits ?? {})
          .map(([k, v]) => `${k} ${v}`)
          .join(', ')}
      </td>
    </>
  );
}

// Pods shows the problem pods in a table, a row a container, and the
// healthy ones by name.
export function Pods({ v }: { v: PodsView }) {
  const { t } = useTranslation();
  const problem = v.pods.filter((p) => p.problem);
  const healthy = v.pods.filter((p) => !p.problem);
  return (
    <>
      {problem.length > 0 && (
        <div className="scroll">
          <table className="t pods" aria-labelledby="snapshot-pods">
            <thead>
              <tr>
                {podCols.map((k) => (
                  <th key={k} scope="col">
                    {t(`snapshot.col.${k}`)}
                  </th>
                ))}
              </tr>
            </thead>
            {/* A row group per pod: its line runs under all its container rows. */}
            {problem.map((p) => {
              const cs = p.containers?.length ? p.containers : [undefined];
              return (
                <tbody key={`${p.namespace}/${p.name}`}>
                  {cs.map((c, i) => (
                    <tr key={c?.name ?? ''}>
                      {i === 0 && (
                        <>
                          <th scope="row" rowSpan={cs.length}>
                            {p.name}
                          </th>
                          <td rowSpan={cs.length}>{p.phase}</td>
                          <td rowSpan={cs.length}>{p.node}</td>
                        </>
                      )}
                      <ContainerCells c={c} />
                    </tr>
                  ))}
                </tbody>
              );
            })}
          </table>
        </div>
      )}
      {healthy.length > 0 && (
        <p className="text">
          {t('snapshot.healthy', { count: healthy.length, names: healthy.map((p) => p.name).join(', ') })}
        </p>
      )}
      {v.more ? (
        <p className="muted">{t('snapshot.morePods')}</p>
      ) : (
        v.total > v.pods.length && (
          <p className="muted">{t('snapshot.shown', { shown: v.pods.length, total: v.total })}</p>
        )
      )}
    </>
  );
}

// bad tells a condition that is not as it should be: Ready is good when
// True, the pressure conditions when False.
const bad = (c: Condition) => (c.type === 'Ready') !== (c.status === 'True');

// NodePart shows the node's conditions, bad ones first, and the containers
// that died on it near the alert's start.
export function NodePart({ v }: { v: NodeView }) {
  const { t } = useTranslation();
  const conditions = (v.node.conditions ?? []).toSorted((a, b) => Number(bad(b)) - Number(bad(a)));
  const deaths = v.died_near_start ?? [];
  return (
    <>
      <b>{v.node.name}</b>
      <ul className="conditions">
        {conditions.map((c) => (
          <li key={c.type} className="text">
            {[`${c.type}=${c.status}`, c.reason, c.message].filter(Boolean).join(' | ')}
          </li>
        ))}
      </ul>
      <p>{t('snapshot.notReadyPods', { count: v.not_ready_pods })}</p>
      {deaths.length > 0 && (
        <div className="scroll">
          <table className="t">
            <caption>{t('snapshot.diedNearStart')}</caption>
            <thead>
              <tr>
                {['pod', 'container', 'reason', 'exit', 'time'].map((k) => (
                  <th key={k} scope="col">
                    {t(`snapshot.col.${k}`)}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {deaths.map((x, i) => (
                <tr key={i}>
                  <th scope="row">{`${x.namespace}/${x.pod}`}</th>
                  <td>{x.container}</td>
                  <td>{x.reason}</td>
                  <td>{x.exit_code}</td>
                  <td>{formatTime(x.finished_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

export function Services({ v }: { v: ServiceView[] }) {
  const { t } = useTranslation();
  return (
    <ul>
      {v.map((s) => {
        const e = s.endpoints;
        const ready = t('hint.endpoints', { ready: e.ready, total: e.ready + e.not_ready + e.terminating });
        const why = s.reason ? reasonText(s.reason, t) : undefined;
        return (
          <li key={`${s.namespace}/${s.name}`} className="text" title={why?.raw}>
            {`${s.name}: ${why?.text ?? ready}`}
          </li>
        );
      })}
    </ul>
  );
}

export function Events({ v }: { v: EventGroup[] }) {
  const { t } = useTranslation();
  return (
    <div className="scroll">
      <table className="t" aria-labelledby="snapshot-events">
        <thead>
          <tr>
            {['time', 'type', 'reason', 'object', 'count', 'message'].map((k) => (
              <th key={k} scope="col">
                {t(`snapshot.col.${k}`)}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {v.map((e, i) => (
            <tr key={i}>
              <th scope="row">{e.last && formatTime(e.last)}</th>
              <td>{e.type}</td>
              <td>{e.noisy ? t('snapshot.noisy', { reason: e.reason }) : e.reason}</td>
              <td>{e.object}</td>
              <td>{e.count}</td>
              <td className="msg">{e.message}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// Owner shows in one line the workload, whether its rollout is done, and its
// current revision, the newest: when it rolled out and with which images.
export function Owner({ v }: { v: OwnerView }) {
  const { t } = useTranslation();
  const w = v.workload;
  const r = v.revisions?.[0];
  // The values stand out like label values: <v> in the copy marks them.
  const val = { v: <span className="label-value" /> };
  return (
    <p className="text muted">
      <Trans
        i18nKey="snapshot.owner"
        values={{ kind: w.kind, name: w.name, ready: w.ready_replicas, replicas: w.replicas }}
        components={val}
      />
      {w.observed_generation < w.generation && `, ${t('snapshot.rollout')}`}
      {r && (
        <>
          {' | '}
          <Trans i18nKey="snapshot.revision" values={{ revision: r.revision }} components={val} />
          {r.created && ` ${t('snapshot.from', { time: formatTime(r.created) })}`}
          {!!r.images?.length && (
            <>
              {', '}
              {/* The image by its name and tag, without the registry. */}
              <Trans
                i18nKey="snapshot.image"
                values={{ images: r.images.map((i) => i.slice(i.lastIndexOf('/') + 1)).join(', ') }}
                components={val}
              />
            </>
          )}
        </>
      )}
    </p>
  );
}

// SnapshotLog is the log of one container run, scrolled to its end, where
// the reason it stopped usually is.
export function SnapshotLog({ l }: { l: LogView }) {
  const { t } = useTranslation();
  const ref = useRef<HTMLPreElement>(null);
  useLayoutEffect(() => {
    const el = ref.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  }, []);
  // Its pod, container and run.
  const title = `${l.pod}/${l.container} ${t(l.previous ? 'snapshot.previous' : 'snapshot.current')}`;
  return (
    <figure>
      <figcaption>{[title, l.truncated && t('snapshot.cut')].filter(Boolean).join(' | ')}</figcaption>
      <pre ref={ref} className="log">
        {l.text}
      </pre>
    </figure>
  );
}
