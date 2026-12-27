// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useTranslation } from 'react-i18next';
import type { PreviewResponse } from '../api/types';

// Confirm is what asks for "I understand": the preview, or a create
// answered with 409 confirm_required.
export type Confirm = { confirm_reasons: string[]; unanswered_peers: number };

// The texts of the server's confirm_reasons, and of left_out, which the dialog
// adds for a preset that lacks labels of the alert.
const reasonKeys: Record<string, string> = {
  matches_many: 'silence.reasons.manyAlerts',
  no_alertname: 'silence.reasons.noAlertname',
  no_cluster: 'silence.reasons.noCluster',
  left_out: 'silence.reasons.leftOut',
};

// Preview tells what the matchers mute (data), and whether that is more than
// the alert to silence (ofAlert), or why it is unknown (error), and asks to
// confirm what confirm gives reasons for. leftOut names the labels of left_out.
export function Preview({
  ofAlert,
  data,
  error,
  confirm,
  leftOut,
  understood,
  onUnderstood,
}: {
  ofAlert: boolean;
  data?: PreviewResponse;
  error?: { text: string; title?: string };
  confirm?: Confirm;
  leftOut?: string;
  understood: boolean;
  onUnderstood: (v: boolean) => void;
}) {
  const { t } = useTranslation();
  const reasons = confirm?.confirm_reasons ?? [];
  return (
    <section className="preview" aria-live="polite">
      {!data && !error && <p className="muted">{t('silence.checking')}</p>}
      {error && (
        <p role="alert" className="text" title={error.title}>
          {error.text}
        </p>
      )}
      {data && (
        <>
          <p>{t('silence.matches', { count: data.matched })}</p>
          {ofAlert && data.matched > 1 && <p className="notice banner">{t('silence.many')}</p>}
          <ul className="matched">
            {data.alerts.map((l, i) => (
              <li key={i} className="text">
                {Object.entries(l)
                  .map(([k, v]) => `${k}=${v}`)
                  .join(', ')}
              </li>
            ))}
          </ul>
        </>
      )}
      {!!confirm?.unanswered_peers && (
        <p className="notice banner">{t('silence.unanswered', { count: confirm.unanswered_peers })}</p>
      )}
      {reasons.length > 0 && (
        <>
          <ul>
            {reasons.map((r) => (
              <li key={r} className="text">
                {reasonKeys[r] ? t(reasonKeys[r], { names: leftOut }) : r}
              </li>
            ))}
          </ul>
          <label>
            <input type="checkbox" checked={understood} onChange={(e) => onUnderstood(e.target.checked)} />
            {t('silence.understand')}
          </label>
        </>
      )}
    </section>
  );
}
