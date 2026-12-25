// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/prom"
)

func TestConditionOf(t *testing.T) {
	all := map[string]string{"ns": "shop", "pod": "api-1", "team": "core"}
	only := func(names ...string) map[string]string {
		m := map[string]string{}
		for _, n := range names {
			m[n] = all[n]
		}
		return m
	}
	whole := func(expr string) condition { return condition{left: expr, leftLabels: all} }
	tests := []struct {
		name, expr string
		want       condition
	}{
		{"number", `x > 1`, condition{left: "x", op: ">", threshold: 1, leftLabels: all}},
		{"number of constants", `x > 2 * 3`, condition{left: "x", op: ">", threshold: 6, leftLabels: all}},
		{"and", `(a / b < 0.5) and (a > 100)`, condition{left: "(a / b)", op: "<", threshold: 0.5, more: true, leftLabels: all}},
		{"without parens", `a < 0.5 AND on(ns) b > 1`, condition{left: "a", op: "<", threshold: 0.5, more: true, leftLabels: all}},
		{"unless in and", `((a > 1) unless on(ns) b) and c == 0`, condition{left: "a", op: ">", threshold: 1, more: true, leftLabels: all}},
		{"expression", `a != b`, condition{left: "a", op: "!=", right: "b", leftLabels: all, rightLabels: all}},
		{
			"expression in and", `(want{j="k"} > have{j="k"}) and (changes(u[10m]) == 0)`,
			condition{left: `want{j="k"}`, op: ">", right: `have{j="k"}`, more: true, leftLabels: all, rightLabels: all},
		},
		// Each side is filtered by the alert's labels that it has.
		{"on", `a > on(ns) b`, condition{left: "a", op: ">", right: "b", leftLabels: all, rightLabels: only("ns")}},
		{"on nothing", `a > on() b`, condition{left: "a", op: ">", right: "b", leftLabels: all, rightLabels: only()}},
		{"ignoring", `a > ignoring(pod) b`, condition{left: "a", op: ">", right: "b", leftLabels: all, rightLabels: only("ns", "team")}},
		{
			"group_left", `a > on(ns) group_left(team) b`,
			condition{left: "a", op: ">", right: "b", leftLabels: only("ns", "pod"), rightLabels: only("ns")},
		},
		{
			"group_right", `a > on(ns) group_right(team) b`,
			condition{left: "a", op: ">", right: "b", leftLabels: only("ns"), rightLabels: only("ns", "pod")},
		},
		// A scalar has no labels to filter by: PromQL refuses "and" on it.
		{"scalar", `a < time() - 3600`, condition{left: "a", op: "<", right: "time() - 3600", leftLabels: all}},
		{"scalar of a vector", `a > scalar(b) * 2`, condition{left: "a", op: ">", right: "scalar(b) * 2", leftLabels: all}},
		// No one comparison to draw: the rule as it is.
		{"or", `a > 1 or b > 2`, whole(`a > 1 or b > 2`)},
		{"or in and", `(a > 1 or b > 2) and c`, whole(`(a > 1 or b > 2) and c`)},
		{"no comparison", `absent(up == 1)`, whole(`absent(up == 1)`)},
		{"no comparison in unless", `a unless b == 1`, whole(`a unless b == 1`)},
		{"bool", `a > bool b`, whole(`a > bool b`)},
		{"number on the left", `(1 < a) and b`, whole(`(1 < a) and b`)},
		{"scalar on the left", `time() > a`, whole(`time() > a`)},
		{"infinite", `(a < +Inf) and b`, whole(`(a < +Inf) and b`)},
		{"unparsable", `a >`, whole(`a >`)},
		// metricsql writes these names without the quotes PromQL needs.
		{"quoted metric", `{"a.b"} > c`, whole(`{"a.b"} > c`)},
		{"quoted label", `a{"b.c"="d"} > e`, whole(`a{"b.c"="d"} > e`)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := conditionOf(tc.expr, all)
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(condition{})); diff != "" {
				t.Errorf("conditionOf(%q) mismatch (-want +got):\n%s", tc.expr, diff)
			}
		})
	}
}

// sidesFake answers each query with the series of the first key it contains.
type sidesFake struct {
	answers map[string][]prom.Series
	exprs   []string
	windows []Window
}

func (q *sidesFake) QueryRange(_ context.Context, expr string, start, end time.Time, step time.Duration) ([]prom.Series, error) {
	q.exprs = append(q.exprs, expr)
	q.windows = append(q.windows, Window{Start: start, End: end, Step: step})
	for k, s := range q.answers {
		if strings.HasPrefix(expr, "("+k+")") {
			return s, nil
		}
	}
	return nil, nil
}

func TestFetchThresholdOfAnotherExpression(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wins := Windows(now.Add(-10*time.Minute), time.Time{}, now)
	r := AlertRule{Expr: `(want > have) and (changes(u[10m]) == 0)`, SeriesLabels: map[string]string{"ns": "shop"}}
	have := prom.Series{Points: [][2]float64{{1, 1}, {2, 2}}}
	q := &sidesFake{answers: map[string][]prom.Series{
		"want": {{Points: [][2]float64{{1, 3}, {2, 3}}}},
		"have": {have},
	}}
	g, err := Fetch(context.Background(), q, r, wins, now)
	if err != nil {
		t.Fatal(err)
	}
	if g.Op != ">" || g.Threshold != nil || g.Bound != "have" || !g.More {
		t.Errorf("Fetch() op %q, threshold %v, bound %q, more %v, want >, nil, have, true", g.Op, g.Threshold, g.Bound, g.More)
	}
	if diff := cmp.Diff([]string{Filter("want", r.SeriesLabels), Filter("have", r.SeriesLabels)}, q.exprs); diff != "" {
		t.Errorf("queries mismatch (-want +got):\n%s", diff)
	}
	if g.Query != q.exprs[0] || g.BoundQuery != q.exprs[1] {
		t.Errorf("Query, BoundQuery = %q, %q, want the sent %q", g.Query, g.BoundQuery, q.exprs)
	}
	if q.windows[0] != q.windows[1] {
		t.Errorf("windows %v, want the same for both sides", q.windows)
	}
	if diff := cmp.Diff(have.Points, g.Windows[0].Bound); diff != "" {
		t.Errorf("Bound mismatch (-want +got):\n%s", diff)
	}

	// Several series: which is the threshold of which is not known.
	q.answers["have"] = []prom.Series{have, have}
	if g, err = Fetch(context.Background(), q, r, wins, now); err != nil {
		t.Fatal(err)
	}
	if g.Windows[0].Bound != nil {
		t.Errorf("Bound of two series = %v, want nil", g.Windows[0].Bound)
	}
}

// Only what is sent is held to the limits of check.
func TestFetchChecksWhatItSends(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wins := Windows(now.Add(-time.Hour), time.Time{}, now)
	q := &querierStub{}
	if _, err := Fetch(context.Background(), q, AlertRule{Expr: `(a < 15) and (predict_linear(a[30d], 86400) < 0)`}, wins, now); err != nil {
		t.Errorf("Fetch(heavy part not drawn) = %v, want nil", err)
	}
	if len(q.steps) != 1 || q.steps[0] != wins[0].Step {
		t.Errorf("steps = %v, want the window's own %v", q.steps, wins[0].Step)
	}
	for _, expr := range []string{`a > max_over_time(b[30d])`, `max_over_time(a[30d]) > b`} {
		q := &querierStub{}
		if _, err := Fetch(context.Background(), q, AlertRule{Expr: expr}, wins, now); err == nil || len(q.exprs) != 0 {
			t.Errorf("Fetch(%q) = %v, sent %q, want refused with nothing sent", expr, err, q.exprs)
		}
	}
	q = &querierStub{}
	if _, err := Fetch(context.Background(), q, AlertRule{Expr: `a > max_over_time(b[6h])`}, wins, now); err != nil {
		t.Fatal(err)
	}
	if len(q.steps) != 2 || q.steps[0] != 36*time.Minute || q.steps[1] != 36*time.Minute {
		t.Errorf("steps = %v, want 36m for both sides", q.steps)
	}
}
