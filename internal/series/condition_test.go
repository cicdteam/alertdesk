// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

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
		{"duration", `(a < time() - 1d) and b`, condition{left: "a", op: "<", right: "time() - 1d", more: true, leftLabels: all}},
		{"duration alone", `time() - a > 1d`, condition{left: "time() - a", op: ">", right: "1d", leftLabels: all}},
		{"end of the query", `a < end()`, condition{left: "a", op: "<", right: "end()", leftLabels: all}},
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
		{"quoted label in by", `sum by ("b-c", ns) (a) > e`, whole(`sum by ("b-c", ns) (a) > e`)},
		{"quoted label in on", `a / on("b-c") b > 5 and e`, whole(`a / on("b-c") b > 5 and e`)},
		{"quoted label in group_left", `a > on(ns) group_left("b-c") b`, whole(`a > on(ns) group_left("b-c") b`)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := conditionOf(tc.expr, all)
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(condition{}), cmpopts.IgnoreFields(condition{}, "match")); diff != "" {
				t.Errorf("conditionOf(%q) mismatch (-want +got):\n%s", tc.expr, diff)
			}
		})
	}
}

// sidesFake answers each query with the series of the first key it contains.
type sidesFake struct {
	answers map[string][]prom.Series
	fail    map[string]error
	exprs   []string
	windows []Window
}

func (q *sidesFake) QueryRange(_ context.Context, expr string, start, end time.Time, step time.Duration) ([]prom.Series, error) {
	q.exprs = append(q.exprs, expr)
	q.windows = append(q.windows, Window{Start: start, End: end, Step: step})
	for k, err := range q.fail {
		if strings.HasPrefix(expr, "("+k+")") {
			return nil, err
		}
	}
	for k, s := range q.answers {
		if expr == k || strings.HasPrefix(expr, "("+k+")") {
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

	// A failed query is an error, to be tried again, not a missing threshold.
	boom := errors.New("boom")
	q.fail = map[string]error{"have": boom}
	if _, err := Fetch(context.Background(), q, r, wins, now); !errors.Is(err, boom) {
		t.Errorf("Fetch() with a failed threshold = %v, want wrapping boom", err)
	}
}

// Each side is asked for by the labels it has.
func TestFetchFiltersEachSide(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wins := Windows(now.Add(-10*time.Minute), time.Time{}, now)
	pts := [][2]float64{{1, 1}}
	q := &sidesFake{answers: map[string][]prom.Series{
		"a": {{Labels: map[string]string{"ns": "shop", "pod": "api-1"}, Points: pts}},
		"b": {{Labels: map[string]string{"ns": "shop", "team": "core"}, Points: pts}},
	}}
	r := AlertRule{
		Expr:         `a > on(ns) group_left(team) b`,
		SeriesLabels: map[string]string{"ns": "shop", "pod": "api-1", "team": "core"},
	}
	g, err := Fetch(context.Background(), q, r, wins, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		Filter("a", map[string]string{"ns": "shop", "pod": "api-1"}),
		Filter("b", map[string]string{"ns": "shop"}),
	}
	if diff := cmp.Diff(want, q.exprs); diff != "" {
		t.Errorf("queries mismatch (-want +got):\n%s", diff)
	}
	if g.Windows[0].Bound == nil {
		t.Error("Bound = nil, want the points of b: team is not matched on")
	}
}

// Without a threshold that is known to be that of the values, the rule is
// drawn whole.
func TestFetchDrawsWholeWithoutPair(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wins := Windows(now.Add(-10*time.Minute), time.Time{}, now)
	one := func(kv ...string) prom.Series {
		s := prom.Series{Labels: map[string]string{}, Points: [][2]float64{{1, 5}}}
		for i := 0; i < len(kv); i += 2 {
			s.Labels[kv[i]] = kv[i+1]
		}
		return s
	}
	app, sidecar := one("pod", "p", "c", "app"), one("pod", "p", "c", "sidecar")
	tests := []struct {
		name, expr  string
		left, right []prom.Series
		wantWhole   bool
	}{
		{"pair", `a > b`, []prom.Series{app}, []prom.Series{app}, false},
		{"threshold of one of two", `a > b`, []prom.Series{app, sidecar}, []prom.Series{app}, true},
		{"threshold of another", `a > b`, []prom.Series{sidecar}, []prom.Series{app}, true},
		{"label of one side only", `a > b`, []prom.Series{app}, []prom.Series{one("pod", "p")}, true},
		{"label of the threshold only", `a > b`, []prom.Series{one("pod", "p")}, []prom.Series{app}, true},
		{"names differ", `a > b`, []prom.Series{one("__name__", "a", "pod", "p")}, []prom.Series{one("__name__", "b", "pod", "p")}, false},
		{"one for both by on", `a > on(pod) b`, []prom.Series{app, sidecar}, []prom.Series{one("pod", "p", "job", "j")}, false},
		{"another by on", `a > on(c) b`, []prom.Series{sidecar}, []prom.Series{app}, true},
		{"one for both by ignoring", `a > ignoring(c) b`, []prom.Series{app, sidecar}, []prom.Series{one("pod", "p")}, false},
		{"scalar", `a > scalar(b)`, []prom.Series{app, sidecar}, []prom.Series{one()}, false},
		{"several thresholds", `a > b`, []prom.Series{app}, []prom.Series{app, sidecar}, true},
		{"no threshold", `a > b`, []prom.Series{app}, nil, true},
		{"no values", `a > b`, nil, []prom.Series{app}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			right := "b"
			if strings.Contains(tc.expr, "scalar") {
				right = "scalar(b)"
			}
			q := &sidesFake{answers: map[string][]prom.Series{"a": tc.left, right: tc.right, tc.expr: {app}}}
			r := AlertRule{Expr: tc.expr, SeriesLabels: map[string]string{"pod": "p"}}
			g, err := Fetch(context.Background(), q, r, wins, now)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantWhole {
				if g.Op != ">" || g.Windows[0].Bound == nil {
					t.Errorf("Fetch(%q) op %q, bound %v, want the threshold drawn", tc.expr, g.Op, g.Windows[0].Bound)
				}
				return
			}
			want := Filter(tc.expr, r.SeriesLabels)
			if g.Query != want || g.Op != "" || g.Bound != "" || g.BoundQuery != "" || g.Windows[0].Bound != nil {
				t.Errorf("Fetch(%q) = %+v, want the rule whole: %s", tc.expr, g, want)
			}
		})
	}

	// The rule has no points either, as after the alert: the values stay.
	q := &sidesFake{answers: map[string][]prom.Series{"a": {app}}}
	g, err := Fetch(context.Background(), q, AlertRule{Expr: `a > b`, SeriesLabels: map[string]string{"pod": "p"}}, wins, now)
	if err != nil {
		t.Fatal(err)
	}
	if g.Op != ">" || g.Empty() {
		t.Errorf("Fetch() with an empty rule = %+v, want the values of a", g)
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
	q = &querierStub{series: []prom.Series{{Points: [][2]float64{{1, 1}}}}}
	if _, err := Fetch(context.Background(), q, AlertRule{Expr: `a > max_over_time(b[6h])`}, wins, now); err != nil {
		t.Fatal(err)
	}
	if len(q.steps) != 2 || q.steps[0] != 36*time.Minute || q.steps[1] != 36*time.Minute {
		t.Errorf("steps = %v, want 36m for both sides", q.steps)
	}
}
