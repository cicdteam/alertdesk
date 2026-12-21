// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { expect, test } from 'vitest';
import { safeHref, safeNext } from './links';

test('safeNext keeps a local path', () => {
  expect(safeNext('/alerts?cluster=prod-1')).toBe('/alerts?cluster=prod-1');
});

test('safeNext sends anything else to /', () => {
  for (const next of [
    '//evil.example.com',
    '/\\evil.example.com',
    '/\t/evil.example.com', // the URL parser drops the tab: //evil.example.com
    'https://evil.example.com',
    'javascript:alert(1)',
    'alerts',
    '',
    null,
  ]) {
    expect(safeNext(next), String(next)).toBe('/');
  }
});

test('safeHref keeps an absolute http(s) URL', () => {
  expect(safeHref('https://wiki.example.com/r')).toBe('https://wiki.example.com/r');
  expect(safeHref('http://wiki.example.com/r?a=1#b')).toBe('http://wiki.example.com/r?a=1#b');
});

test('safeHref drops anything else', () => {
  for (const url of [
    'javascript:alert(1)',
    ' javascript:alert(1)',
    'JAVASCRIPT:alert(1)',
    'data:text/html,x',
    '/relative',
    '//wiki.example.com/r',
    'ftp://x',
    '',
    undefined,
  ]) {
    expect(safeHref(url), String(url)).toBe(undefined);
  }
});
