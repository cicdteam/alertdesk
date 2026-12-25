// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type uPlot from 'uplot';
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

export type SharedAxis = {
  // join adds a chart and returns what takes it out.
  join: (u: uPlot) => () => void;
  // width is axisWidth for the value axis of u.
  width: (u: uPlot, labels: string[] | null) => number;
};

// sharedAxis gives the value axes of the charts that join it one width, the
// widest any of them needed: under each other they show the same time at the
// same place. A chart that needs more has the others drawn again.
export function sharedAxis(): SharedAxis {
  const charts = new Set<uPlot>();
  let widest = axisWidth(null);
  return {
    join: (u) => {
      charts.add(u);
      return () => charts.delete(u);
    },
    width: (u, labels) => {
      const need = axisWidth(labels);
      if (need > widest) {
        widest = need;
        charts.forEach((c) => c !== u && c.redraw(false, true));
      }
      return widest;
    },
  };
}
