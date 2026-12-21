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

const badges = (alert: Pick<Alert, 'status' | 'state' | 'silenced_by'>, clusterState?: ClusterRow['state']) =>
  [...render(<StatusBadge alert={alert} clusterState={clusterState} />).container.children].map((b) => b.textContent);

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
  expect(badges({ status: 'resolved', state: 'active', silenced_by: [] }, 'no_data')).toEqual([
    'resolved',
    'state unknown',
  ]);
});
