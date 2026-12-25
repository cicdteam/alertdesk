// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useTranslation } from 'react-i18next';
import { Link } from 'react-router';
import type { SourceStatus } from '../api/types';
import { usePoll } from '../lib/usePoll';

// LostClusters says that the alerts of some clusters are not known now, as
// their Alertmanager does not answer: a feed without them looks calm. It is
// one short link to the dashboard, whose tiles tell more, however many they
// are; nothing while all are heard.
export function LostClusters() {
  const { t } = useTranslation();
  const sources = usePoll<SourceStatus[]>('/api/v1/sources').data ?? [];
  const names = (of: SourceStatus[]) => [...new Set(of.flatMap((s) => s.clusters ?? []))].sort();
  const total = names(sources).length;
  // One stale source is enough, as for the tile of the cluster.
  const lost = names(sources.filter((s) => s.stale));
  if (lost.length === 0) {
    return null;
  }
  const text =
    lost.length === 1
      ? t('lost.one', { name: lost[0] })
      : lost.length === total
        ? t('lost.all')
        : t('lost.some', { lost: lost.length, count: total });
  return (
    <Link className="lost" to="/" aria-label={text} title={lost.join(', ')}>
      <span className="badge notice wide-only">{text}</span>
      <span className="badge notice narrow-only">{t('lost.short', { lost: lost.length })}</span>
    </Link>
  );
}
