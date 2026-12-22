// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n from 'i18next';
import { beforeEach, expect, test } from 'vitest';
import type { Summary } from '../api/types';
import { initI18n } from '../i18n';
import { hintParts } from './hint';

const startsAt = '2026-12-18T13:50:00Z';

// at is startsAt moved by m minutes.
const at = (m: number) => new Date(Date.parse(startsAt) + m * 60e3).toISOString();

const parts = (h: Summary | undefined, lang = 'en') => hintParts(h, startsAt, i18n.getFixedT(lang));

const crash: Summary = {
  pods: 2,
  restarts: 4,
  reasons: { OOMKilled: 1 },
  exit_code: 137,
  limit: '512Mi',
  rollout_at: at(-7),
  images: ['app:1.42', 'app:1.43'],
};

beforeEach(async () => {
  await initI18n('en');
});

test('hintParts tells restarts and a deploy', () => {
  expect(parts(crash)).toEqual(['OOMKilled x4, exit 137, limit 512Mi', 'deploy 7m before (1.42 -> 1.43)']);
});

test('hintParts in Russian', async () => {
  await initI18n('ru');
  expect(parts(crash, 'ru')).toEqual([
    'OOMKilled x4, код выхода 137, лимит 512Mi',
    'деплой за 7\u00a0мин до начала (1.42 -> 1.43)',
  ]);
});

test('hintParts says what did not happen when pods were found', () => {
  expect(parts({ pods: 2 })).toEqual(['no restarts']);
});

test('hintParts claims nothing about the pods past a cut list', () => {
  expect(parts({ pods: 500, more_pods: true })).toEqual(['checked the first 500 pods']);
  expect(parts({ pods: 500, more_pods: true }, 'ru')[0]).toBe('проверены первые 500 подов');
});

test('hintParts tells a wait instead of no restarts', () => {
  expect(parts({ pods: 1, waiting: { reason: 'ImagePullBackOff', image: 'r/x:0' } }, 'ru')).toEqual([
    'ожидание ImagePullBackOff',
  ]);
});

test('hintParts lists several reasons by count, then name', () => {
  expect(parts({ pods: 1, restarts: 3, reasons: { Error: 1, OOMKilled: 2 }, rollout_at: at(-30) })).toEqual([
    'restarts 3: OOMKilled, Error',
    'deploy 30m before',
  ]);
  expect(parts({ restarts: 2, reasons: { Error: 1, Completed: 1 } })).toEqual(['restarts 2: Completed, Error']);
  expect(parts({ restarts: 2 })).toEqual(['restarts 2']);
});

// The limit explains a container killed, not one that failed by itself.
test('hintParts tells the memory limit only of a killed container', () => {
  const h = { restarts: 4, limit: '2Gi' };
  expect(parts({ ...h, reasons: { Error: 4 }, exit_code: 1 })).toEqual(['Error x4, exit 1']);
  expect(parts({ ...h, reasons: { Error: 4 }, exit_code: 137 })).toEqual(['Error x4, exit 137, limit 2Gi']);
  expect(parts({ ...h, reasons: { OOMKilled: 4 } })).toEqual(['OOMKilled x4, limit 2Gi']);
});

test('hintParts with no target says only that', () => {
  expect(parts({ no_target: 'no access', restarts: 2 })).toEqual(['no target: no access to the cluster']);
});

test('hintParts counts a deploy within 1 h before or any time after', () => {
  expect(parts({ pods: 1, rollout_at: at(-120) })).toEqual(['no restarts']);
  expect(parts({ pods: 1, rollout_at: at(-60) })).toEqual(['no restarts', 'deploy 1h before']);
  expect(parts({ pods: 1, rollout_at: at(3) })).toEqual(['no restarts', 'deploy 3m after']);
  // An alert may burn for months: not "deploy 10392 min after".
  expect(parts({ pods: 1, rollout_at: at(10_392) })).toEqual(['no restarts', 'deploy 7d 5h after']);
  expect(parts({ pods: 1, rollout_at: at(0) })).toEqual(['no restarts', 'deploy 1m before']);
  expect(parts({ rollout_at: at(3), images: ['app', 'registry.example.com:5000/app:1.43'] })).toEqual([
    'deploy 3m after (app -> 1.43)',
  ]);
});

test('hintParts tells endpoints and node conditions', () => {
  expect(parts({ endpoints: { ready: 0, total: 3 } })).toEqual(['endpoints 0/3 ready']);
  expect(parts({ endpoints: { ready: 3, total: 3 } })).toEqual([]);
  expect(parts({ node_conditions: ['NetworkUnavailable'] })).toEqual(['node: NetworkUnavailable']);
  expect(parts({ node_conditions: ['MemoryPressure', 'Ready'] })).toEqual(['node: MemoryPressure, Ready']);
});

test('hintParts without a hint is empty', () => {
  expect(parts(undefined)).toEqual([]);
});
