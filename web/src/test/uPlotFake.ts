// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type uPlot from 'uplot';

// UPlotFake stands in for uPlot, which needs a canvas that jsdom lacks; it
// keeps what each chart was given. Use: vi.mock('uplot', () =>
// import('../test/uPlotFake')).
export default class UPlotFake {
  static made: UPlotFake[] = [];
  opts: uPlot.Options;
  data: uPlot.AlignedData;
  destroyed = false;
  redraws = 0;

  constructor(opts: uPlot.Options, data: uPlot.AlignedData) {
    this.opts = opts;
    this.data = data;
    UPlotFake.made.push(this);
  }

  setSize(): void {}

  redraw(): void {
    this.redraws++;
  }

  destroy(): void {
    this.destroyed = true;
  }
}
