// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { Matcher, Silence } from '../api/types';

// deploymentOf is the deployment that matchers name.
export const deploymentOf = (ms: Matcher[]) => ms.find((m) => m.name === 'deployment')?.value;

// halves is what to remove or extend for s, one of all: s alone, or both
// silences of a deployment where the server names the other half of s
// (pair_id), the deployment's own before that of its pods.
export function halves(s: Silence, all: Silence[]): [Silence, ...Silence[]] {
  const other = s.pair_id && all.find((x) => x.source === s.source && x.id === s.pair_id);
  if (!other) {
    return [s];
  }
  return deploymentOf(s.matchers) ? [s, other] : [other, s];
}
