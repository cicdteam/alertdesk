// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { formatTime } from '../lib/format';

// graphTip is the text under the cursor of a graph at x (Unix seconds): the
// time to the second, then each series that has a value there, by its name
// in names and its value ys[i] formatted by fmt.
export function graphTip(
  x: number,
  ys: (number | null | undefined)[],
  names: string[],
  fmt: (v: number) => string,
): string {
  return [
    formatTime(new Date(x * 1000).toISOString(), undefined, true),
    ...ys.flatMap((y, i) => (y == null ? [] : [[names[i], fmt(y)].filter(Boolean).join(' ')])),
  ].join(' | ');
}

// timeTicks labels the time axis at splits (Unix seconds) like the rest of
// the page: 24 hours in the active language. The dates are in the title of its
// window: with them the labels would run into each other.
export function timeTicks(splits: number[]): string[] {
  return splits.map((s) => formatTime(new Date(s * 1000).toISOString(), new Date(s * 1000)));
}

// axisWidth is the width in px of a value axis with labels: its ticks, then
// about 7 px a character of the longest.
export function axisWidth(labels: string[] | null): number {
  return Math.max(50, 20 + 7 * Math.max(0, ...(labels ?? []).map((l) => l.length)));
}
