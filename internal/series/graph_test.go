// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/prom"
)

type querierStub struct {
	series []prom.Series
	err    error
	exprs  []string
	steps  []time.Duration
	spans  []time.Duration
}

func (q *querierStub) QueryRange(_ context.Context, expr string, start, end time.Time, step time.Duration) ([]prom.Series, error) {
	q.exprs = append(q.exprs, expr)
	q.steps = append(q.steps, step)
	q.spans = append(q.spans, end.Sub(start))
	return q.series, q.err
}

func TestFetchCutsToFiveSeries(t *testing.T) {
	var all []prom.Series
	for _, n := range []int{6, 3, 0, 5, 1, 4, 2} {
		all = append(all, prom.Series{Labels: map[string]string{"pod": fmt.Sprintf("p%d", n)}, Points: [][2]float64{{1, 2}}})
	}
	q := &querierStub{series: all}
	r := AlertRule{Expr: `rate(x[5m]) > 0.05`, SeriesLabels: map[string]string{"ns": "shop"}}
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wins := Windows(now.Add(-10*time.Minute), time.Time{}, now)
	g, err := Fetch(context.Background(), q, r, wins, now)
	if err != nil {
		t.Fatal(err)
	}
	w := g.Windows[0]
	if len(w.Series) != 5 || w.Total != 7 {
		t.Fatalf("series = %d, total = %d, want 5 and 7", len(w.Series), w.Total)
	}
	for i, s := range w.Series {
		if want := fmt.Sprintf("p%d", i); s.Labels["pod"] != want {
			t.Errorf("series %d = %s, want %s", i, s.Labels["pod"], want)
		}
	}
	wantQ := Filter("rate(x[5m])", r.SeriesLabels)
	if g.Query != wantQ || q.exprs[0] != wantQ {
		t.Errorf("query = %q, sent %q, want %q", g.Query, q.exprs[0], wantQ)
	}
	if g.Op != ">" || g.Threshold == nil || *g.Threshold != 0.05 {
		t.Errorf("op = %q, threshold = %v", g.Op, g.Threshold)
	}
	if !g.TakenAt.Equal(now) || g.Empty() {
		t.Errorf("TakenAt = %v, Empty = %v", g.TakenAt, g.Empty())
	}
	if diff := cmp.Diff(wins[0], w.Window); diff != "" {
		t.Errorf("window mismatch (-want +got):\n%s", diff)
	}
}

func TestFetchNonFiniteThresholdMarshals(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wins := Windows(now.Add(-10*time.Minute), time.Time{}, now)
	for _, expr := range []string{`up < +Inf`, `x > -Inf`, `x != NaN`} {
		g, err := Fetch(context.Background(), &querierStub{}, AlertRule{Expr: expr}, wins, now)
		if err != nil {
			t.Errorf("Fetch(%q) = %v", expr, err)
			continue
		}
		if _, err := json.Marshal(g); err != nil {
			t.Errorf("Fetch(%q): json.Marshal(graph) = %v", expr, err)
		}
	}
}

func TestFetchPropagatesErrors(t *testing.T) {
	boom := errors.New("boom")
	now := time.Now()
	wins := Windows(now.Add(-time.Hour), time.Time{}, now)
	_, err := Fetch(context.Background(), &querierStub{err: boom}, AlertRule{Expr: "up"}, wins, now)
	if !errors.Is(err, boom) {
		t.Errorf("Fetch error = %v, want wrapping boom", err)
	}
	if _, err := Fetch(context.Background(), &querierStub{}, AlertRule{Expr: "up"}, nil, now); err == nil {
		t.Error("Fetch with no windows: nil error")
	}
}

// huge is a 309-digit number: finite, but times any unit or step it is +Inf.
var huge = "1" + strings.Repeat("0", 308)

func TestFetchRefusesHeavyRules(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wins := Windows(now.Add(-time.Hour), time.Time{}, now)
	for _, expr := range []string{
		`rate(x[30d]) > 1`,
		`sum(increase(errors_total[30d])) / sum(increase(requests_total[30d])) > 0.01`,
		`absent_over_time(x[25h])`,
		`rate(x[200000d]) > 1`,
		`max_over_time(rate(x[5m])[1d:]) > 1`,
		`max_over_time(rate(x[5m])[10m:1m]) > 1`,
		`max_over_time(sum(x)[10m]) > 1`,
		`rate(x[5m]`,
		`max_over_time(x[361i]) > 0`,       // 66m at the window's step, 40h at the raised one
		`sum(max_over_time(x[7000i])) > 0`, // 21h at the window's step
		`rate(x[1h-300y]) > 0`,             // negative: overflowed into a decades-long step
		`rate(y) + 0 * max_over_time(x[1m-1000000000i]) > 0`,
		// Implicit subqueries: VictoriaMetrics evaluates these as subqueries.
		`max_over_time(sum(x)) > 1`,
		`rate(sum(x)) > 1`,
		`sum(x) offset 1d > 1`,
		`sum(x) @ end() > 1`,
		`rate(x[5m]) offset 1h > 1`,
		`count_over_time(x > 0) > 1`,
		`quantile_over_time(0.9, sum(x)) > 1`,
		// Finite parts that sum to NaN or overflow at the sent step: Go's
		// float to int conversion of them differs between CPUs.
		`max_over_time(x[` + huge + `i-` + huge + `i]) > 0`,
		`rate(x[` + huge + `y-` + huge + `y]) > 0`,
		`rate(x[1h-` + huge + `y]) > 0`,
		`rate(x[9223372036854775808ms]) > 0`, // exactly 2^63
	} {
		q := &querierStub{}
		_, err := Fetch(context.Background(), q, AlertRule{Expr: expr}, wins, now)
		if !errors.Is(err, ErrRefused) {
			t.Errorf("Fetch(%q) error = %v, want ErrRefused", expr, err)
		}
		if len(q.exprs) != 0 {
			t.Errorf("Fetch(%q) sent %q, want nothing", expr, q.exprs)
		}
	}
}

// TestFetchNeverSendsRuleWindowOver24h checks the 24h cap at the step
// actually sent, for windows given in steps ("[Ni]") that grow with it.
func TestFetchNeverSendsRuleWindowOver24h(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for _, firing := range []time.Duration{time.Minute, time.Hour, 5 * time.Hour, 9 * time.Hour} {
		wins := Windows(now.Add(-firing), time.Time{}, now)
	rules:
		for n := int64(1); n <= 10000; n++ {
			q := &querierStub{}
			expr := fmt.Sprintf("max_over_time(x[%di]) > 0", n)
			_, err := Fetch(context.Background(), q, AlertRule{Expr: expr}, wins, now)
			if err != nil && !errors.Is(err, ErrRefused) {
				t.Fatalf("Fetch(%q) = %v", expr, err)
			}
			for _, step := range q.steps {
				if w := time.Duration(n) * step; w > 24*time.Hour {
					t.Errorf("firing %s: Fetch(%q) sent step %s, the TSDB reads %s", firing, expr, step, w)
					break rules // one example per span is enough
				}
			}
		}
	}
}

func TestFetchAcceptsOrdinaryRules(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wins := Windows(now.Add(-time.Hour), time.Time{}, now)
	for _, expr := range []string{
		`rate(x[5m]) > 1`,
		`sum by(pod)(rate(x[5m])) > 1`,
		`histogram_quantile(0.99, sum by(le)(rate(x[5m]))) > 1`,
		`x offset 1h > 1`,
		`rate(x[5m] offset 1h) > 1`,
		`x @ end() > 1`,
		`rate(x) > 1`,
		`quantile_over_time(0.9, x[5m]) > 1`,
		`predict_linear(x[1h], 3600) < 0`,
		`time() - timestamp(x) > 60`,
		`absent_over_time(up{job="api"}[5m])`,
		`sum(rate(errors_total[5m])) / sum(rate(requests_total[5m])) > 0.01`,
	} {
		q := &querierStub{}
		if _, err := Fetch(context.Background(), q, AlertRule{Expr: expr}, wins, now); err != nil || len(q.exprs) != 1 {
			t.Errorf("Fetch(%q) = %v, sent %d queries, want 1", expr, err, len(q.exprs))
		}
	}
}

func TestCheckReasons(t *testing.T) {
	for expr, want := range map[string]string{
		`max_over_time(rate(x[5m])[1h:1m])`:    "graph refused: rule has a subquery",
		`max_over_time(sum(x))`:                "graph refused: rule has an implicit subquery (max_over_time of an expression)",
		`sum(x) offset 1d`:                     "graph refused: rule has an implicit subquery (offset, @ or a window on an expression)",
		`rate(x[1h-300y])`:                     "graph refused: rule reads a negative window",
		`rate(x[25h])`:                         "graph refused: rule reads a window over 24h0m0s",
		`rate(x[` + huge + `y-` + huge + `y])`: "graph refused: rule reads a window over 24h0m0s",
		`rate(x[` + huge + `i-` + huge + `i])`: "graph refused: rule reads a window over 24h0m0s",
		`rate(x[1h-` + huge + `y])`:            "graph refused: rule reads a window over 24h0m0s",
		`rate(x[9223372036854775808ms])`:       "graph refused: rule reads a window over 24h0m0s",
		`rate(x[1.5s-2s])`:                     "graph refused: rule reads a negative window",
	} {
		if _, err := check(expr, 10*time.Second); err == nil || err.Error() != want {
			t.Errorf("check(%q) = %v, want %q", expr, err, want)
		}
	}
}

func TestFetchRaisesStepForLongWindows(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	wins := Windows(now.Add(-time.Hour), time.Time{}, now)
	q := &querierStub{}
	g, err := Fetch(context.Background(), q, AlertRule{Expr: `increase(x[6h]) > 1`}, wins, now)
	if err != nil {
		t.Fatalf("Fetch() = %v", err)
	}
	if len(q.steps) != 1 || q.steps[0] < 36*time.Minute {
		t.Errorf("steps = %v, want one step >= 36m", q.steps)
	}
	if g.Windows[0].Step != q.steps[0] {
		t.Errorf("stored step = %v, want the sent %v", g.Windows[0].Step, q.steps[0])
	}

	// A fresh alert's 31m window is shorter than the raised step of a 24h rule
	// window: the window grows back to one step, which the client accepts.
	q = &querierStub{}
	fresh := Windows(now.Add(-time.Minute), time.Time{}, now)
	g, err = Fetch(context.Background(), q, AlertRule{Expr: `increase(x[24h]) > 1`}, fresh, now)
	if err != nil {
		t.Fatalf("Fetch() = %v", err)
	}
	if len(q.steps) != 1 || q.spans[0] < q.steps[0] || !g.Windows[0].End.Equal(fresh[0].End) {
		t.Errorf("24h window on a fresh alert: spans %v steps %v end %v, want span >= step ending at %v",
			q.spans, q.steps, g.Windows[0].End, fresh[0].End)
	}

	q = &querierStub{}
	if _, err := Fetch(context.Background(), q, AlertRule{Expr: `rate(x[1h]) > 1`}, wins, now); err != nil {
		t.Fatalf("Fetch() = %v", err)
	}
	if len(q.steps) != 1 || q.steps[0] != wins[0].Step {
		t.Errorf("1h window: steps = %v, want %v", q.steps, wins[0].Step)
	}
}
