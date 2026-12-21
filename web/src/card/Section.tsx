// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { ReactNode } from 'react';
import { useTranslation } from 'react-i18next';

// Section is one part of the card that loads on its own, a panel under its
// title: a skeleton while it loads; on error the error text, the raw
// reason in its title, with a retry button, then what children it still
// has; else its children.
export function Section({
  title,
  state,
  error,
  errorTitle,
  onRetry,
  children,
}: {
  title: string;
  state: 'loading' | 'error' | 'ready';
  error?: string;
  errorTitle?: string;
  onRetry?: () => void;
  children?: ReactNode;
}) {
  const { t } = useTranslation();
  return (
    <section className="panel" aria-busy={state === 'loading'}>
      <h2>{title}</h2>
      {state === 'loading' && <div className="skeleton" />}
      {state === 'error' && (
        <p className="line">
          {error && (
            <span className="text" title={errorTitle}>
              {error}
            </span>
          )}
          {onRetry && (
            <button type="button" onClick={onRetry}>
              {t('poll.retry')}
            </button>
          )}
        </p>
      )}
      {state !== 'loading' && children}
    </section>
  );
}
