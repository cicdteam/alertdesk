// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { beforeEach, expect, test, vi } from 'vitest';
import { initI18n } from '../i18n';
import { graphTip, timeTicks } from './graphTip';

const x = Date.parse('2026-12-18T14:12:30Z') / 1000;
// The graph formats each value in the language and unit of its axis.
const fmt = (v: number) => (v === 31.8 ? '31,8Mi' : String(v));

beforeEach(async () => {
  await initI18n('ru');
  vi.useFakeTimers({ now: new Date('2026-12-18T15:00:00Z'), toFake: ['Date'] });
});

test('graphTip tells the time and each value at the point', () => {
  expect(graphTip(x, [31.8, 2], ['series-a', 'series-b'], fmt)).toBe('14:12:30 | series-a 31,8Mi | series-b 2');
});

test('graphTip leaves out a series without a value there', () => {
  expect(graphTip(x, [null, 2, undefined], ['series-a', 'series-b', 'series-c'], String)).toBe('14:12:30 | series-b 2');
});

test('graphTip shows the value alone for a series without a name', () => {
  expect(graphTip(x, [0.5], [''], String)).toBe('14:12:30 | 0.5');
});

test('graphTip dates a point of another day', () => {
  expect(graphTip(x - 86_400, [1], ['a'], String)).toBe('17 дек., 14:12:30 | a 1');
});

// The time axis follows the language: 24 hours, the date only off today.
test('timeTicks labels the time axis in 24 hours with the date off today', () => {
  const at = (iso: string) => Date.parse(iso) / 1000;
  expect(timeTicks([at('2026-12-18T14:05:00Z'), at('2026-12-18T22:30:00Z'), at('2026-12-17T23:55:00Z')])).toEqual([
    '14:05',
    '22:30',
    '17 дек., 23:55',
  ]);
});
