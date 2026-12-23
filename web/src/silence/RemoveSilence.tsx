// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { ApiError, sendJSON } from '../api/client';
import type { Silence } from '../api/types';
import { ConfirmDialog } from '../components/ConfirmDialog';
import { matcherText } from './Matchers';
import { deploymentOf, whereText, type halves } from './pair';
import { errorText } from './SilenceDialog';

// RemoveSilence asks before it expires silences, one or the two of a
// deployment (halves), and onDone runs once they are gone. The two go in turn:
// when one stays, it tells which is removed and which still mutes, and asks
// again for that alone. Expiring one twice is harmless.
export function RemoveSilence({
  silences,
  onClose,
  onDone,
}: {
  silences: ReturnType<typeof halves>;
  onClose: () => void;
  onDone: () => void;
}) {
  const { t } = useTranslation();
  const [left, setLeft] = useState<Silence[]>(silences);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<{ text: string; title?: string }>();
  // Set on click, before a render could disable the button.
  const sending = useRef(false);
  const two = silences.length > 1;

  // failed words why a silence stays, and of two also what became of each:
  // half when the first is removed.
  const failed = (e: ApiError, half: boolean) => {
    if (!two) {
      return e.code === 'not found' ? { text: t('silence.alreadyGone') } : errorText(e, t);
    }
    // Without an answer of Alertmanager it may be removed.
    const unknown = e.status === 0 || (e.status >= 500 && e.code !== 'alertmanager');
    const why = errorText(e, t);
    return { ...why, text: `${t(`silence.removed.${half ? 'half' : 'none'}${unknown ? 'Unknown' : ''}`)}\n${why.text}` };
  };
  const remove = async () => {
    if (sending.current) {
      return;
    }
    sending.current = true;
    setBusy(true);
    setError(undefined);
    let rest = left;
    for (const s of left) {
      try {
        await sendJSON('DELETE', `/api/v1/silences/${encodeURIComponent(s.source)}/${encodeURIComponent(s.id)}`);
      } catch (e) {
        if (!(e instanceof ApiError)) {
          throw e;
        }
        // One of the two that is gone already mutes nothing: on to the other.
        if (!two || e.code !== 'not found') {
          sending.current = false;
          setBusy(false);
          setLeft(rest);
          setError(failed(e, rest.length < silences.length));
          return;
        }
      }
      rest = rest.slice(1);
    }
    onClose();
    onDone();
  };
  // Closed half done, one of the two is gone for the caller to show.
  const close = () => {
    onClose();
    if (left.length < silences.length) {
      onDone();
    }
  };

  const matchers = left.map((s) => s.matchers.map(matcherText).join(', '));
  const where = whereText(silences[0], t);
  const name = deploymentOf(left.flatMap((s) => s.matchers));
  return (
    <ConfirmDialog
      text={(left.length > 1
        ? [t('silence.removeBoth', { name }), where, ...matchers]
        : [t('silence.removeAsk', { matchers: matchers[0] }), where]
      ).join('\n\n')}
      confirmLabel={t('silence.remove')}
      onConfirm={remove}
      onClose={close}
      busy={busy}
      error={error}
    />
  );
}
