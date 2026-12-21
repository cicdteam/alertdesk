// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { expect, test } from 'vitest';
import { bucket, rank } from './severity';

const order = ['critical', 'warning', 'info'];

test('bucket keeps a known severity and marks the rest ?', () => {
  expect(bucket('info', order)).toBe('info');
  expect(bucket('warninig', order)).toBe('?');
  expect(bucket('', order)).toBe('?');
});

test('rank of ? is the rank of warning', () => {
  expect(rank('critical', order)).toBe(0);
  expect(rank('info', order)).toBe(2);
  expect(rank('?', order)).toBe(rank('warning', order));
  expect(rank('warninig', order)).toBe(rank('warning', order));
});

test('rank of ? is the middle without warning', () => {
  expect(rank('?', ['p1', 'p2', 'p3'])).toBe(1);
});
