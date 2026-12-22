// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { render, screen } from '@testing-library/react';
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

// Taken away while open, a dialog does not give the focus back by itself.
test('Modal is named and gives the focus back once it is taken away', () => {
  const view = (open: boolean) => (
    <>
      <button type="button">Opener</button>
      {open && (
        <Modal label="Silence the alert" onClose={() => {}}>
          <input aria-label="Comment" />
        </Modal>
      )}
    </>
  );
  const { rerender } = render(view(false));
  screen.getByText('Opener').focus();
  rerender(view(true));
  expect(screen.getByRole('dialog', { name: 'Silence the alert' })).toBeTruthy();
  screen.getByLabelText('Comment').focus();
  rerender(view(false));
  expect(document.activeElement).toBe(screen.getByText('Opener'));
});
