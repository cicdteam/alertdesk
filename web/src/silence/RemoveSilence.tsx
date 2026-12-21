// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { ApiError, sendJSON } from '../api/client';
import type { Silence } from '../api/types';
import { ConfirmDialog } from '../components/ConfirmDialog';
import { matcherText } from './Matchers';
import { errorText } from './SilenceDialog';

// RemoveSilence asks before it expires s; onDone runs once s is gone.
export function RemoveSilence({
  silence: s,
  onClose,
  onDone,
}: {
  silence: Silence;
  onClose: () => void;
  onDone: () => void;
}) {
  const { t } = useTranslation();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<{ text: string; title?: string }>();
  // Set on click, before a render could disable the button.
  const sending = useRef(false);
  const remove = () => {
    if (sending.current) {
      return;
    }
    sending.current = true;
    setBusy(true);
    setError(undefined);
    sendJSON('DELETE', `/api/v1/silences/${encodeURIComponent(s.source)}/${encodeURIComponent(s.id)}`).then(
      () => {
        onClose();
        onDone();
      },
      (e: unknown) => {
        if (!(e instanceof ApiError)) {
          throw e;
        }
        sending.current = false;
        setBusy(false);
        setError(e.status === 404 ? { text: t('silence.alreadyGone') } : errorText(e, t));
      },
    );
  };
  return (
    <ConfirmDialog
      text={t('silence.removeAsk', { matchers: s.matchers.map(matcherText).join(', ') })}
      confirmLabel={t('silence.remove')}
      onConfirm={remove}
      onClose={onClose}
      busy={busy}
      error={error}
    />
  );
}
