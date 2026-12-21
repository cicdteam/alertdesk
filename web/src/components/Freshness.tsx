// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { formatTime } from '../lib/format';

// ago is the time since then, in the largest unit that is at least 1.
function ago(lang: string, s: number): string {
  const f = new Intl.RelativeTimeFormat(lang, { style: 'short' });
  if (s < 60) {
    return f.format(-s, 'second');
  }
  return s < 3600 ? f.format(-Math.floor(s / 60), 'minute') : f.format(-Math.floor(s / 3600), 'hour');
}

// Freshness says how old the shown data is and, when offline, that it is the
// last data the page got. failed tells that the last answer was an error, on
// which the poll may have stopped: then it offers onRetry.
export function Freshness({
  updatedAt,
  offline,
  failed,
  onRetry,
}: {
  updatedAt?: Date;
  offline: boolean;
  failed?: boolean;
  onRetry?: () => void;
}) {
  const { t, i18n } = useTranslation();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, []);
  if (!updatedAt) {
    return null;
  }
  const s = Math.max(0, Math.round((now - updatedAt.getTime()) / 1000));
  return (
    <>
      <span className="freshness">{t('freshness.updated', { ago: ago(i18n.language, s) })}</span>
      {offline && (
        <p role="status" className="notice offline">
          {t('freshness.offline', { time: formatTime(updatedAt.toISOString(), new Date(now)) })}
        </p>
      )}
      {failed && !offline && (
        <p role="status" className="notice offline">
          {t('freshness.failed')}{' '}
          <button type="button" onClick={onRetry}>
            {t('poll.retry')}
          </button>
        </p>
      )}
    </>
  );
}

// LoadFailed stands in for a page whose first load failed, with a retry.
export function LoadFailed({ onRetry }: { onRetry: () => void }) {
  const { t } = useTranslation();
  return (
    <>
      <p role="alert">{t('poll.failed')}</p>
      <button type="button" onClick={onRetry}>
        {t('poll.retry')}
      </button>
    </>
  );
}
