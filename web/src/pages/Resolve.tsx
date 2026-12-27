// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import { Navigate, useLocation, useParams } from 'react-router';
import type { Resolution } from '../api/types';
import { LoadFailed } from '../components/Freshness';
import { feedUrl } from '../lib/feedUrl';
import { usePoll } from '../lib/usePoll';

// The parameters of a group link that are no labels, and the label names the
// API takes.
const notLabels = ['at', 'source', 'fingerprint'];
const labelName = /^[a-zA-Z_][a-zA-Z0-9_]*$/;

// Resolve opens a link from chat: /f/<source>/<fingerprint>?at=<unix> for one
// alert, /f/<source>?label.<name>=<value> for a group, where a plain
// <name>=<value> is a label too unless label.<name> is given. It leads to the
// card or the feed, and asks again every 15 s while the alert is not
// received yet.
export function Resolve() {
  const { t } = useTranslation();
  const { source = '', fingerprint } = useParams();
  const { search } = useLocation();
  const { path, labels } = useMemo(() => {
    const q = new URLSearchParams(search);
    const p = new URLSearchParams({ source });
    if (fingerprint) {
      p.set('fingerprint', fingerprint);
    }
    const at = q.get('at');
    if (at) {
      p.set('at', at);
    }
    const labels: Record<string, string> = {};
    for (const [k, v] of q) {
      const label = k.startsWith('label.') ? k : `label.${k}`;
      const plain = !fingerprint && !notLabels.includes(k) && labelName.test(k) && !q.has(label);
      if (k === label || plain) {
        p.append(label, v);
        labels[label.slice('label.'.length)] = v;
      }
    }
    return { path: `/api/v1/resolve?${p}`, labels };
  }, [source, fingerprint, search]);
  const { data, error, reload, updatedAt } = usePoll<Resolution>(path, { until: (r) => r.kind !== 'not_yet' });

  switch (data?.kind) {
    case 'alert': {
      // upto, the time of the answer, tells the card which firings more
      // counted: a later firing or a reload of the card adds none.
      const upto = (updatedAt ?? new Date()).toISOString();
      const q = data.more ? `?${new URLSearchParams({ more: `${data.more}`, upto })}` : '';
      return <Navigate replace to={`/a/${data.id}${q}`} />;
    }
    case 'feed':
      return <Navigate replace to={feedUrl({ source: data.source || undefined, labels })} />;
    case 'not_yet':
      return <p>{t('resolve.notYet')}</p>;
    case 'expired':
      return <p>{t('resolve.expired')}</p>;
  }
  if (error?.ownStatus === 400) {
    return <p role="alert">{t('resolve.bad')}</p>;
  }
  return error ? <LoadFailed onRetry={reload} /> : null;
}
