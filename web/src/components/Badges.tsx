// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useTranslation } from 'react-i18next';
import type { Alert } from '../api/types';
import { bucket } from '../lib/severity';
import type { ClusterState } from '../lib/useClusterStates';

// SeverityBadge shows the bucket of severity, "?" when it is not in order,
// and count after it when given.
export function SeverityBadge({ severity, order, count }: { severity: string; order: string[]; count?: number }) {
  const b = bucket(severity, order);
  return (
    <span className={`badge sev-${b === '?' ? 'unknown' : b}`}>
      {b}
      {count !== undefined && ` ${count}`}
    </span>
  );
}

// expiry is how far before the last heartbeat of a cluster an alert may end
// and still have ended with it: Alertmanager drops both at nearly the same
// time once their Prometheus is gone.
const expiry = 5 * 60_000;

// unknown tells that the status of alert is not known: its cluster has no
// data, or it ended when the heartbeat of its cluster did, so nobody said
// that the problem is over.
function unknown(alert: Pick<Alert, 'status' | 'ends_at'>, cluster?: ClusterState): boolean {
  return (
    cluster?.state === 'no_data' ||
    (cluster?.state === 'no_heartbeat' &&
      alert.status === 'resolved' &&
      // Without either time the comparison is with NaN: false.
      Date.parse(alert.ends_at ?? '') >= Date.parse(cluster.since ?? '') - expiry)
  );
}

// StatusBadge shows firing or resolved, whether the alert is silenced or
// inhibited, and that its state is unknown while its cluster is not heard
// from.
// The alert is a whole one or its brief, which only tells silenced. In a list
// of firing alerts alone (allFiring) firing goes without saying.
export function StatusBadge({
  alert,
  cluster,
  allFiring,
}: {
  alert: Pick<Alert, 'status' | 'state' | 'ends_at'> & ({ silenced_by: string[] } | { silenced: boolean });
  cluster?: ClusterState;
  allFiring?: boolean;
}) {
  const { t } = useTranslation();
  const silenced = 'silenced' in alert ? alert.silenced : alert.silenced_by.length > 0;
  return (
    <>
      {!allFiring && <span className={`badge status-${alert.status}`}>{t(`status.${alert.status}`)}</span>}
      {silenced && <span className="badge status-muted">{t('status.silenced')}</span>}
      {!silenced && alert.state === 'suppressed' && <span className="badge status-muted">{t('status.inhibited')}</span>}
      {unknown(alert, cluster) && <span className="badge notice">{t('status.unknown')}</span>}
    </>
  );
}
