// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Shared teardown: Vitest runs without globals, so Testing Library does not
// clean up by itself.

import { cleanup } from '@testing-library/react';
import i18n from 'i18next';
import { afterEach, vi } from 'vitest';
import { forgetKept } from '../lib/useKept';

// jsdom has <dialog> without showModal.
HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) {
  this.open = true;
};

afterEach(async () => {
  cleanup();
  forgetKept();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  localStorage.clear();
  if (i18n.isInitialized) {
    await i18n.changeLanguage('en');
  }
  delete document.documentElement.dataset.theme;
  document.documentElement.removeAttribute('lang');
});
