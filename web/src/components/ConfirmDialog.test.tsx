// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { render, screen } from '@testing-library/react';
import { expect, test } from 'vitest';
import { initI18n } from '../i18n';
import { ConfirmDialog } from './ConfirmDialog';

// The confirming button stands out like the other primary buttons.
test('ConfirmDialog marks the confirming button as primary', async () => {
  await initI18n('en');
  render(<ConfirmDialog text="Remove?" confirmLabel="Remove" onConfirm={() => {}} onClose={() => {}} />);
  expect(screen.getByRole('button', { name: 'Remove' }).classList.contains('primary')).toBe(true);
  expect(screen.getByRole('button', { name: 'Cancel' }).classList.contains('primary')).toBe(false);
});
