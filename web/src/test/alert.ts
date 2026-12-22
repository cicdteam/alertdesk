// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { Alert } from '../api/types';

// makeAlert is a firing warning of app api in prod-1 that started at 14:00
// on 2026-12-18, with p over it.
export function makeAlert(p: Partial<Alert> & Pick<Alert, 'id'>): Alert {
  return {
    source: 'am-1',
    cluster: 'prod-1',
    fingerprint: `fp-${p.id}`,
    alertname: 'KubePodCrashLooping',
    severity: 'warning',
    app: 'api',
    node: '',
    status: 'firing',
    state: 'active',
    silenced_by: [],
    inhibited_by: [],
    starts_at: '2026-12-18T14:00:00Z',
    last_seen_at: '2026-12-18T14:59:00Z',
    labels: {},
    annotations: {},
    generator_url: '',
    snapshot_status: 'ok',
    received_at: '2026-12-18T14:00:01Z',
    updated_at: '2026-12-18T14:59:00Z',
    starts_24h: 1,
    ...p,
  };
}
