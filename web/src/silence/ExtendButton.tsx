// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useId } from 'react';
import { useTranslation } from 'react-i18next';
import type { Silence } from '../api/types';
import { formatDuration } from '../lib/format';
import { useSession } from '../session';
import { earliestEnd, longestSilence } from './pair';

// ExtendButton extends silences, one or the two of a deployment. It is off, and
// says why, before they have started, as an update starts at once and would mute
// from now, and when they cannot end any later.
export function ExtendButton({
  silences,
  now,
  label,
  onClick,
}: {
  silences: [Silence, ...Silence[]];
  now: Date;
  label?: string; // for a list, where the word alone does not tell what it extends
  onClick: () => void;
}) {
  const { t } = useTranslation();
  const { settings } = useSession();
  const whyId = useId();
  const longest = longestSilence(settings);
  const why =
    silences[0].state === 'pending'
      ? t('silence.notStarted')
      : earliestEnd(silences, now.getTime()) > now.getTime() + longest
        ? t('silence.limitReached', { max: formatDuration(longest) })
        : undefined;
  return (
    <>
      <button type="button" disabled={!!why} aria-label={label} aria-describedby={why && whyId} onClick={onClick}>
        {t('silence.extend')}
      </button>
      {why && (
        <span id={whyId} className="muted">
          {why}
        </span>
      )}
    </>
  );
}
