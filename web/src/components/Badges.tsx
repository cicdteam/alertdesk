// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useTranslation } from 'react-i18next';
import type { Alert, ClusterRow } from '../api/types';
import { bucket } from '../lib/severity';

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

// StatusBadge shows firing or resolved, whether the alert is silenced or
// inhibited, and that its state is unknown while its cluster has no data.
// The alert is a whole one or its brief, which only tells silenced. In a list
// of firing alerts alone (allFiring) firing goes without saying.
export function StatusBadge({
  alert,
  clusterState,
  allFiring,
}: {
  alert: Pick<Alert, 'status' | 'state'> & ({ silenced_by: string[] } | { silenced: boolean });
  clusterState?: ClusterRow['state'];
  allFiring?: boolean;
}) {
  const { t } = useTranslation();
  const silenced = 'silenced' in alert ? alert.silenced : alert.silenced_by.length > 0;
  return (
    <>
      {!allFiring && <span className={`badge status-${alert.status}`}>{t(`status.${alert.status}`)}</span>}
      {silenced && <span className="badge status-muted">{t('status.silenced')}</span>}
      {!silenced && alert.state === 'suppressed' && <span className="badge status-muted">{t('status.inhibited')}</span>}
      {clusterState === 'no_data' && <span className="badge notice">{t('status.unknown')}</span>}
    </>
  );
}
