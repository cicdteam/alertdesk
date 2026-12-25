// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/prom"
)

// A graph of what the TSDB has says more than none.
func TestFetchUsesPartialAnswer(t *testing.T) {
	line := []prom.Series{containerSeries("a", "app", 0, 1)}
	for _, tc := range []struct {
		name      string
		expr      string
		wantBound bool
	}{
		{name: "number as threshold", expr: "x > 1"},
		{name: "queried threshold", expr: "x > y", wantBound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := AlertRule{Expr: tc.expr, SeriesLabels: line[0].Labels}
			fetch := func(err error) Graph {
				t.Helper()
				g, err := Fetch(context.Background(), &querierStub{series: line, err: err}, rule, []Window{hourWindow()}, time.Time{})
				if err != nil {
					t.Fatalf("Fetch() = %v", err)
				}
				return g
			}
			whole := fetch(nil)
			if whole.Empty() || (whole.Windows[0].Bound != nil) != tc.wantBound {
				t.Fatalf("Fetch() = %+v, want points, and those of a threshold: %t", whole, tc.wantBound)
			}
			if d := cmp.Diff(whole, fetch(fmt.Errorf("prom: %w", prom.ErrPartial))); d != "" {
				t.Errorf("Fetch() of partial answers (-whole +partial):\n%s", d)
			}
		})
	}
}

func TestFetchResourcesPartialAnswer(t *testing.T) {
	line := []prom.Series{containerSeries("a", "app", 0, 1)}
	q := &resourcesFake{
		answers: map[string][]prom.Series{memoryMetric: line, cpuMetric: line, throttlingMetric: line},
		fail:    map[string]error{cpuMetric: fmt.Errorf("prom: %w", prom.ErrPartial)},
	}
	got := fetchResources(t, q, []Line{{"a", "app"}}, hourWindow(), hourWindow())
	if !got.Partial || len(got.Failed) != 0 {
		t.Errorf("Partial = %t, Failed = %v, want true and none", got.Partial, got.Failed)
	}
	if len(q.exprs) != 6 {
		t.Errorf("%d queries, want 6", len(q.exprs))
	}
	for i, w := range got.Windows {
		if len(valuesAt(w.CPU, 0)) != 1 {
			t.Errorf("window %d: %d values of cpu, want 1", i, len(valuesAt(w.CPU, 0)))
		}
	}

	q.fail = nil
	if fetchResources(t, q, []Line{{"a", "app"}}, hourWindow()).Partial {
		t.Error("Partial = true for whole answers, want false")
	}
}
