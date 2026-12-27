// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useMemo } from 'react';
import type { ClusterRow, Dashboard } from '../api/types';
import { usePoll } from './usePoll';

// ClusterState is the state of a cluster and since when it is not heard from.
export type ClusterState = Pick<ClusterRow, 'state' | 'since'>;

// useClusterStates is the state of each cluster by name, from the dashboard
// every 15 s; empty until it answers. The states stay the same objects while
// nothing in them changes, for the memoized rows of the feed.
export function useClusterStates(): Record<string, ClusterState> {
  const { data } = usePoll<Dashboard>('/api/v1/dashboard');
  const states = JSON.stringify((data?.clusters ?? []).map((c) => [c.name, { state: c.state, since: c.since }]));
  return useMemo(() => Object.fromEntries(JSON.parse(states) as [string, ClusterState][]), [states]);
}
