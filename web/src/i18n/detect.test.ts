// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { afterEach, expect, test, vi } from 'vitest';
import i18n from 'i18next';
import { initI18n } from '.';

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
});

// A new browser gets the first of its languages that alertdesk speaks: a
// Russian speaker whose system is in another language still gets Russian.
test.each([
  { languages: ['ru-RU', 'en-US'], want: 'ru' },
  { languages: ['de-DE', 'ru'], want: 'ru' },
  { languages: ['en-GB', 'ru-RU'], want: 'en' },
  { languages: ['de-DE'], want: 'en' },
])('initI18n picks $want for $languages', async ({ languages, want }) => {
  vi.spyOn(navigator, 'languages', 'get').mockReturnValue(languages);
  vi.spyOn(navigator, 'language', 'get').mockReturnValue(languages[0] ?? '');
  await initI18n();
  expect(i18n.language).toBe(want);
});
