// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Severity buckets come from the settings' severity_order, most severe
// first. A severity outside the order is the bucket "?".

// bucket is sev when it is in order, else "?".
export function bucket(sev: string, order: string[]): string {
  return order.includes(sev) ? sev : '?';
}

// rank is the place of sev in order; "?" (and any severity outside the
// order) ranks as warning, or in the middle when there is no warning.
export function rank(sev: string, order: string[]): number {
  const i = order.indexOf(sev);
  if (i >= 0) {
    return i;
  }
  const w = order.indexOf('warning');
  return w >= 0 ? w : Math.floor(order.length / 2);
}
