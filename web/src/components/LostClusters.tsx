// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useTranslation } from 'react-i18next';
import { Link } from 'react-router';
import type { SourceStatus } from '../api/types';
import { usePoll } from '../lib/usePoll';

// LostClusters says that the alerts of some clusters are not known now, as
// their Alertmanager does not answer or their heartbeat stopped, and which of
// the two it is: a feed without them looks calm. It is one short link to the
// dashboard, whose tiles tell more, however many they are; nothing while all
// are heard.
export function LostClusters() {
  const { t } = useTranslation();
  const sources = usePoll<SourceStatus[]>('/api/v1/sources').data ?? [];
  const names = (of: (string[] | undefined)[]) => [...new Set(of.flatMap((n) => n ?? []))].sort();
  const total = names(sources.map((s) => s.clusters)).length;
  // One stale source is enough, as for the tile of the cluster, and no data
  // comes before no heartbeat.
  const lost = names(sources.map((s) => (s.stale ? s.clusters : [])));
  const silent = names(sources.map((s) => s.silent)).filter((n) => !lost.includes(n));
  if (lost.length + silent.length === 0) {
    return null;
  }
  const told = (kind: 'lost' | 'silent', of: string[]) => ({
    text:
      of.length === 1
        ? t(`${kind}.one`, { name: of[0] })
        : of.length === total
          ? t(`${kind}.all`)
          : t(`${kind}.some`, { lost: of.length, count: total }),
    short: t(`${kind}.short`, { lost: of.length }),
    title: of.join(', '),
  });
  const both = t('lost.both', { lost: lost.length, silent: silent.length });
  const { text, short, title } =
    silent.length === 0
      ? told('lost', lost)
      : lost.length === 0
        ? told('silent', silent)
        : {
            text: both,
            short: both,
            title: [t('lost.one', { name: lost.join(', ') }), t('silent.one', { name: silent.join(', ') })].join('\n'),
          };
  return (
    <Link className="lost" to="/" aria-label={text} title={title}>
      <span className="badge notice wide-only">{text}</span>
      <span className="badge notice narrow-only">{short}</span>
    </Link>
  );
}
