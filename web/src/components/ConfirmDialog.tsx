// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useEffect, useRef, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';

// Modal is a <dialog> named label, shown with showModal while it is mounted:
// Esc closes it through onClose and focus stays inside. Unmounting it takes
// it away and gives the focus back to what had it, or to the page when that
// is gone too. While blocked Esc does nothing.
export function Modal({
  className,
  label,
  blocked = false,
  onClose,
  children,
}: {
  className?: string;
  label: string;
  blocked?: boolean;
  onClose: () => void;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  const from = useRef<Element>(null);
  useEffect(() => {
    const d = ref.current;
    from.current ??= document.activeElement;
    // Strict mode runs this twice; showModal on an open dialog may throw.
    if (d && !d.open) {
      d.showModal();
    }
    // The browser does so only for a dialog that was closed, not taken away.
    return () => {
      const opener = from.current;
      if (opener instanceof HTMLElement && opener.isConnected && opener !== document.body) {
        opener.focus();
      } else {
        document.getElementById('main')?.focus({ preventScroll: true });
      }
    };
  }, []);
  return (
    <dialog
      ref={ref}
      className={className}
      aria-label={label}
      onCancel={(e) => {
        if (blocked) {
          e.preventDefault();
        }
      }}
      // A browser may close it on a second Esc without a cancel to prevent.
      onClose={() => (blocked ? ref.current?.showModal() : onClose())}
    >
      {children}
    </dialog>
  );
}

// ConfirmDialog asks before an action. While busy it stays open and its
// buttons wait: error tells why the action failed.
export function ConfirmDialog({
  text,
  confirmLabel,
  onConfirm,
  onClose,
  busy = false,
  error,
}: {
  text: string;
  confirmLabel: string;
  onConfirm: () => void;
  onClose: () => void;
  busy?: boolean;
  error?: { text: string; title?: string };
}) {
  const { t } = useTranslation();
  return (
    <Modal label={text} blocked={busy} onClose={onClose}>
      <p className="text">{text}</p>
      {error && (
        <p role="alert" className="text" title={error.title}>
          {error.text}
        </p>
      )}
      <p className="line">
        <button type="button" className="primary" disabled={busy} onClick={onConfirm}>
          {confirmLabel}
        </button>
        <button type="button" disabled={busy} onClick={onClose}>
          {t('dialog.cancel')}
        </button>
      </p>
    </Modal>
  );
}
