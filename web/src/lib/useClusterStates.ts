// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useMemo } from 'react';
import type { ClusterRow, Dashboard } from '../api/types';
import { usePoll } from './usePoll';

// useClusterStates is the state of each cluster by name, from the dashboard
// every 15 s; empty until it answers. A no_data cluster makes the state of
// its alerts unknown.
export function useClusterStates(): Record<string, ClusterRow['state']> {
  const { data } = usePoll<Dashboard>('/api/v1/dashboard');
  return useMemo(() => Object.fromEntries((data?.clusters ?? []).map((c) => [c.name, c.state])), [data]);
}
