// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useTranslation } from 'react-i18next';
import type { Alert } from '../api/types';
import { Modal } from '../components/ConfirmDialog';
import { usePoll } from '../lib/usePoll';
import { useSession } from '../session';
import { SilenceDialog } from './SilenceDialog';

// SilenceById opens the silence dialog with preset on alert id, which the
// caller knows only by id, and calls onDone once the silence is created.
// Until the alert loads a dialog says so, and why when the load fails; an
// alert that is gone (404) leaves nothing to retry. A user without the right
// to silence gets only a dialog that says so.
export function SilenceById({
  id,
  preset,
  onClose,
  onDone,
}: {
  id: number;
  preset: 'app' | 'deployment' | 'node';
  onClose: () => void;
  onDone?: () => void;
}) {
  const { t } = useTranslation();
  const { can_silence } = useSession().me;
  const { data, error, reload } = usePoll<Alert>(can_silence ? `/api/v1/alerts/${id}` : null, { until: () => true });
  if (data) {
    return <SilenceDialog alert={data} preset={preset} onClose={onClose} onDone={onDone} />;
  }
  const gone = error?.ownStatus === 404;
  // No right and no alert leave nothing to retry: the dialog only tells why.
  const final = !can_silence || gone;
  const why = !can_silence ? 'silence.forbidden' : gone ? 'silence.alertGone' : error ? 'poll.failed' : undefined;
  return (
    <Modal className="silence" label={t('silence.title')} onClose={onClose}>
      <p role={why ? 'alert' : undefined}>{t(why ?? 'silence.loadingAlert')}</p>
      <p className="line">
        {error && !gone && (
          <button type="button" onClick={reload}>
            {t('poll.retry')}
          </button>
        )}
        <button type="button" onClick={onClose}>
          {t(final ? 'dialog.close' : 'dialog.cancel')}
        </button>
      </p>
    </Modal>
  );
}
