// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n from 'i18next';
import { beforeEach, expect, test } from 'vitest';
import { initI18n } from '../i18n';
import { hintParts, hintTitle } from './hint';
import { reasonText } from './reasons';

// Every reason internal/snapshot gives for no target (resolve.go NoTarget,
// noNode, noSelectorExpr), a skipped snapshot (plan.go Skip, skipError,
// invalid; runner.go), a failed one (runner.go expire, failInternal,
// ErrBudget through Collect) and a part it could not read (collect.go
// partFail, noPods; ServiceRef.Reason), and the statuses of such a part.
const goReasons = [
  'not found',
  'no access',
  'unauthorized',
  'no pods found',
  'no target in labels',
  'instance is not a node',
  'workload selector uses matchExpressions',
  'service has no selector',
  'more than 20 pods in namespace',
  'pods have different owners',
  'route not found',
  'route has no rule 3',
  'route rule has no service backends',
  'excluded',
  'excluded namespace',
  'policy',
  'no Kubernetes access configured',
  'no Kubernetes client for the cluster',
  'invalid label alertdesk_selector',
  'not taken before the deadline (queue backlog)',
  'internal error',
  'request budget exhausted',
  'resolving target: request budget exhausted',
  'forbidden',
  'not_found',
  'budget',
];

// Names that stay as they are in Russian text: labels and Kubernetes.
const names = new Set(['namespace', 'instance', 'alertdesk_selector', 'Kubernetes']);

beforeEach(async () => {
  await initI18n('en');
});

test.each(goReasons)('reasonText words %j in Russian', (raw) => {
  const got = reasonText(raw, i18n.getFixedT('ru'));
  expect(got.raw).toBe(undefined);
  expect(got.text).not.toBe('');
  expect(got.text.match(/[A-Za-z_]+/g)?.filter((w) => !names.has(w)) ?? []).toEqual([]);
  expect(reasonText(raw, i18n.getFixedT('en')).text).not.toMatch(/^reason\./);
});

test('reasonText in the words of the plan', () => {
  const ru = (raw: string) => reasonText(raw, i18n.getFixedT('ru')).text;
  // Any kind of target: a pod, a workload or a service.
  expect(ru('not found')).toBe('цель не найдена в кластере');
  expect(ru('no pods found')).toBe('подов не найдено');
  expect(ru('no target in labels')).toBe('в лейблах нет цели');
  expect(ru('no access')).toBe('нет доступа к кластеру');
  expect(ru('unauthorized')).toBe('кластер отклонил токен');
  expect(ru('route has no rule 3')).toBe('в маршруте нет правила 3');
  expect(ru('invalid label pod')).toBe('лейбл pod пустой или неверный');
});

test('reasonText keeps an unknown reason for the title', () => {
  expect(reasonText('boom', i18n.getFixedT('ru'))).toEqual({ text: 'снимок не снят', raw: 'boom' });
  expect(reasonText('boom', i18n.getFixedT('en'))).toEqual({ text: 'snapshot not taken', raw: 'boom' });
});

test('hintParts words the reason for no target, without saying it twice', () => {
  const hint = (no_target: string) => hintParts({ no_target }, '2026-12-18T13:50:00Z', i18n.getFixedT('ru'));
  expect(hint('no pods found')).toEqual(['нет цели: подов не найдено']);
  expect(hint('not found')).toEqual(['цель не найдена в кластере']);
  expect(hint('no target in labels')).toEqual(['в лейблах нет цели']);
  // An unknown one says only that there is no snapshot.
  expect(hint('boom')).toEqual(['снимок не снят']);
});

test('hintTitle keeps an unknown reason for no target for the title', () => {
  const t = i18n.getFixedT('en');
  expect(hintTitle({ no_target: 'boom' }, t)).toBe('boom');
  expect(hintTitle({ no_target: 'not found' }, t)).toBe(undefined);
  expect(hintTitle({ pods: 2 }, t)).toBe(undefined);
  expect(hintTitle(undefined, t)).toBe(undefined);
});
