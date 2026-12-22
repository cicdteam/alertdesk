// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { render, screen } from '@testing-library/react';
import { StrictMode } from 'react';
import { expect, test } from 'vitest';
import { initI18n } from '../i18n';
import { ConfirmDialog, Modal } from './ConfirmDialog';

// The confirming button stands out like the other primary buttons.
test('ConfirmDialog marks the confirming button as primary', async () => {
  await initI18n('en');
  render(<ConfirmDialog text="Remove?" confirmLabel="Remove" onConfirm={() => {}} onClose={() => {}} />);
  expect(screen.getByRole('button', { name: 'Remove' }).classList.contains('primary')).toBe(true);
  expect(screen.getByRole('button', { name: 'Cancel' }).classList.contains('primary')).toBe(false);
});

// view is a page with a button, unless it is gone, and the dialog open, if any.
const view = (open?: string, opener = true) => (
  <StrictMode>
    <main id="main" tabIndex={-1}>
      {opener && <button type="button">Opener</button>}
      {open && (
        <Modal key={open} label={open} onClose={() => {}}>
          <input aria-label={`Comment of ${open}`} />
        </Modal>
      )}
    </main>
  </StrictMode>
);

// Taken away while open, a dialog does not give the focus back by itself.
test('Modal is named and gives the focus back once it is taken away', () => {
  const { rerender } = render(view());
  screen.getByText('Opener').focus();
  rerender(view('Silence'));
  expect(screen.getByRole('dialog', { name: 'Silence' })).toBeTruthy();
  screen.getByLabelText('Comment of Silence').focus();
  rerender(view());
  expect(document.activeElement).toBe(screen.getByText('Opener'));
});

// The dialog that says an alert loads gives way to the one that silences it.
test('Modal gives the focus back through the dialog that replaced it', () => {
  const { rerender } = render(view());
  screen.getByText('Opener').focus();
  rerender(view('Loading'));
  screen.getByLabelText('Comment of Loading').focus();
  rerender(view('Silence'));
  screen.getByLabelText('Comment of Silence').focus();
  rerender(view());
  expect(document.activeElement).toBe(screen.getByText('Opener'));
});

// A silenced row leaves its table while the dialog is open; Safari gives a
// clicked button no focus.
test('Modal gives the focus to the page when its opener is gone or had none', () => {
  const { rerender } = render(view());
  screen.getByText('Opener').focus();
  rerender(view('Silence'));
  rerender(view('Silence', false));
  rerender(view(undefined, false));
  expect(document.activeElement).toBe(screen.getByRole('main'));

  screen.getByRole('main').blur();
  rerender(view('Silence', false));
  rerender(view(undefined, false));
  expect(document.activeElement).toBe(screen.getByRole('main'));
});
