// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// The vitest config fixes the time zone at UTC.

import { beforeEach, expect, test } from 'vitest';
import { initI18n } from '../i18n';
import { formatDuration, formatStamp, formatTime, goDuration, since } from './format';

const now = new Date('2026-12-18T15:00:00Z');

beforeEach(async () => {
  await initI18n('en');
});

test('formatTime shows only the time today', () => {
  expect(formatTime('2026-12-18T13:50:00Z', now)).toBe('13:50');
  expect(formatTime('2026-12-18T13:50:07Z', now, true)).toBe('13:50:07');
});

test('formatTime adds the date before today', () => {
  const s = formatTime('2026-12-17T13:50:00Z', now);
  expect(s).toContain('17');
  expect(s).toContain('13:50');
});

test('formatTime adds the year of another year', () => {
  expect(formatTime('2049-01-10T09:00:00Z', now)).toContain('2049');
  expect(formatTime('2026-12-17T13:50:00Z', now)).not.toContain('2026');
});

// Read elsewhere and later "14:48" says neither which day nor whose clock.
test('formatStamp has the date and the time zone, today too', () => {
  expect(formatStamp(new Date().toISOString())).toMatch(/^[A-Z][a-z]{2} \d{1,2}, \d\d:\d\d UTC$/);
  expect(formatStamp('2049-01-10T09:00:00Z')).toBe('Jan 10, 2049, 09:00 UTC');
});

test('goDuration reads the duration text of Go', () => {
  expect(goDuration('1h')).toBe(3600e3);
  expect(goDuration('1h30m')).toBe(5400e3);
  expect(goDuration('168h')).toBe(7 * 86_400e3);
  expect(goDuration('90s')).toBe(90e3);
  expect(goDuration('')).toBe(0);
});

test('formatDuration shows the two largest units', () => {
  expect(formatDuration(12 * 60e3)).toBe('12m');
  expect(formatDuration(90 * 60e3)).toBe('1h 30m');
  expect(formatDuration((26 * 60 + 5) * 60e3 + 7e3)).toBe('1d 2h');
  expect(formatDuration(60 * 60e3 + 7e3)).toBe('1h');
});

test('formatDuration shows seconds under a minute', () => {
  expect(formatDuration(30e3)).toBe('30s');
  expect(formatDuration(0)).toBe('0s');
});

// A line breaks between units, never between a number and its unit.
test('formatDuration in Russian keeps each number with its unit', async () => {
  await initI18n('ru');
  expect(formatDuration(12 * 60e3)).toBe('12\u00a0мин');
  expect(formatDuration((8 * 60 + 34) * 1e3)).toBe('8\u00a0мин 34\u00a0с');
  expect(formatDuration(30 * 3600e3)).toBe('1\u00a0д. 6\u00a0ч');
});

test('since is the duration until now', () => {
  expect(since('2026-12-18T13:50:00Z', now)).toBe('1h 10m');
});

test('a duration of an invalid time is zero', () => {
  expect(formatDuration(Number.NaN)).toBe('0s');
  expect(since('', now)).toBe('0s');
  expect(since(undefined as unknown as string, now)).toBe('0s');
});
