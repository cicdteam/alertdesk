// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { render } from '@testing-library/react';
import { beforeEach, expect, test } from 'vitest';
import type { Alert, ClusterRow } from '../api/types';
import { initI18n } from '../i18n';
import { SeverityBadge, StatusBadge } from './Badges';

beforeEach(async () => {
  await initI18n('en');
});

const badges = (
  alert: Pick<Alert, 'status' | 'state' | 'silenced_by' | 'ends_at'>,
  cluster?: Pick<ClusterRow, 'state' | 'since'>,
) =>
  [...render(<StatusBadge alert={alert} cluster={cluster} />).container.children].map((b) => b.textContent);

test('SeverityBadge shows the bucket', () => {
  const order = ['critical', 'warning', 'info'];
  const { container } = render(
    <>
      <SeverityBadge severity="critical" order={order} />
      <SeverityBadge severity="warninig" order={order} />
    </>,
  );
  expect([...container.children].map((b) => [b.textContent, b.className])).toEqual([
    ['critical', 'badge sev-critical'],
    ['?', 'badge sev-unknown'],
  ]);
});

test('StatusBadge tells silenced, inhibited and unknown state', () => {
  expect(badges({ status: 'firing', state: 'active', silenced_by: [] })).toEqual(['firing']);
  expect(badges({ status: 'firing', state: 'suppressed', silenced_by: ['abc'] })).toEqual(['firing', 'silenced']);
  expect(badges({ status: 'firing', state: 'suppressed', silenced_by: [] })).toEqual(['firing', 'inhibited']);
  expect(badges({ status: 'resolved', state: 'active', silenced_by: [] }, { state: 'no_data' })).toEqual([
    'resolved',
    'state unknown',
  ]);
});

// Alertmanager drops the heartbeat and the other alerts of a dead Prometheus
// at nearly the same time, so an end up to 5 minutes before the last
// heartbeat is doubted too.
test('StatusBadge doubts the end of an alert that came with the end of the heartbeat', () => {
  const since = '2026-12-18T10:00:00Z';
  const resolved = (ends_at?: string) => ({ status: 'resolved' as const, state: 'active', silenced_by: [], ends_at });
  const silent = { state: 'no_heartbeat' as const, since };
  const unknown = ['resolved', 'state unknown'];
  expect(badges(resolved('2026-12-18T10:00:30Z'), silent)).toEqual(unknown);
  expect(badges(resolved('2026-12-18T09:55:00Z'), silent)).toEqual(unknown);
  expect(badges(resolved('2026-12-18T09:54:59Z'), silent)).toEqual(['resolved']);
  expect(badges({ status: 'firing', state: 'active', silenced_by: [] }, silent)).toEqual(['firing']);
  // The cluster never had a heartbeat.
  expect(badges(resolved('2026-12-18T10:00:30Z'), { state: 'no_heartbeat' })).toEqual(['resolved']);
  expect(badges(resolved('2026-12-18T10:00:30Z'), { state: 'ok', since })).toEqual(['resolved']);
});
