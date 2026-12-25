// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cicdteam/alertdesk/internal/prom"
)

const maxSeries = 5

// Querier is satisfied by *prom.Client.
type Querier interface {
	QueryRange(ctx context.Context, expr string, start, end time.Time, step time.Duration) ([]prom.Series, error)
}

// AlertRule is a rule matched to an alert; stored as alert_metrics.rule.
type AlertRule struct {
	Group        string            `json:"group"`
	File         string            `json:"file,omitempty"`
	Name         string            `json:"name"`
	Expr         string            `json:"expr"`
	For          time.Duration     `json:"for"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	MatchBy      string            `json:"match_by"`
	SeriesLabels map[string]string `json:"series_labels"`
}

// WindowData is the series of one window.
type WindowData struct {
	Window
	Series []prom.Series `json:"series"`
	Total  int           `json:"total"` // series returned before the cut to 5
	// Bound is the threshold over the window, when it is Graph.Bound; nil
	// unless that is one series, compared with every one of Series.
	Bound [][2]float64 `json:"bound,omitempty"`
}

// Graph is stored as alert_metrics.fire / .tail, and served live. With an Op
// its series are the left side of the rule's comparison, and the right side
// is Threshold, a number, or Bound, an expression with its own points.
type Graph struct {
	Query      string       `json:"query"`
	Op         string       `json:"op,omitempty"`
	Threshold  *float64     `json:"threshold,omitempty"`
	Bound      string       `json:"bound,omitempty"`
	BoundQuery string       `json:"bound_query,omitempty"`
	More       bool         `json:"more,omitempty"` // the rule has other conditions too
	Windows    []WindowData `json:"windows"`
	TakenAt    time.Time    `json:"taken_at"`
}

// Empty reports whether no window has a series.
func (g Graph) Empty() bool {
	for _, w := range g.Windows {
		if len(w.Series) > 0 {
			return false
		}
	}
	return true
}

// stepFloor is the least step at which exprs may be sent for wins, or the
// error of check: a window over 1h in one of them raises it to at least a
// tenth of that window. They are checked again at the step sent, so a window
// given in steps ("[Ni]"), which grows with the step, stays within the cap.
func stepFloor(exprs []string, wins []Window) (time.Duration, error) {
	var floor time.Duration
	for _, w := range wins {
		for _, expr := range exprs {
			ruleWin, err := check(expr, w.Step)
			if err != nil {
				return 0, err
			}
			if ruleWin > longRuleWindow {
				floor = max(floor, (ruleWin/10 + time.Second - 1).Truncate(time.Second))
			}
		}
	}
	for _, w := range wins {
		for _, expr := range exprs {
			if _, err := check(expr, max(w.Step, floor)); err != nil {
				return 0, err
			}
		}
	}
	return floor, nil
}

// Fetch queries every window for the sides of the rule's comparison (see
// conditionOf) filtered to the alert's series, at a step of stepFloor or more.
// Values without a threshold known to be theirs say less than the condition:
// the rule is drawn whole then, if that has points. It returns ErrRefused,
// sending nothing, when check refuses a side.
func Fetch(ctx context.Context, q Querier, r AlertRule, wins []Window, now time.Time) (Graph, error) {
	if len(wins) == 0 {
		return Graph{}, errors.New("no window")
	}
	c := conditionOf(r.Expr, r.SeriesLabels)
	g, err := fetch(ctx, q, c, wins, now)
	if err != nil || c.right == "" || slices.ContainsFunc(g.Windows, func(w WindowData) bool {
		return w.Bound != nil && len(w.Series) > 0
	}) {
		return g, err
	}
	whole, err := fetch(ctx, q, condition{left: r.Expr, leftLabels: r.SeriesLabels}, wins, now)
	if errors.Is(err, ErrRefused) || (err == nil && whole.Empty()) {
		return g, nil
	}
	return whole, err
}

// fetch queries every window for the sides of c.
func fetch(ctx context.Context, q Querier, c condition, wins []Window, now time.Time) (Graph, error) {
	sent := []string{c.left}
	if c.right != "" {
		sent = append(sent, c.right)
	}
	minStep, err := stepFloor(sent, wins)
	if err != nil {
		return Graph{}, err
	}
	g := Graph{Query: Filter(c.left, c.leftLabels), Op: c.op, More: c.more, TakenAt: now}
	switch {
	case c.right != "":
		g.Bound, g.BoundQuery = c.right, Filter(c.right, c.rightLabels)
	case c.op != "":
		g.Threshold = &c.threshold
	}
	for _, w := range wins {
		w.Step = max(w.Step, minStep)
		if start := w.End.Add(-w.Step); start.Before(w.Start) {
			w.Start = start // the client refuses a step over the span: widen to one step
		}
		got, err := q.QueryRange(ctx, g.Query, w.Start, w.End, w.Step)
		if err != nil && !errors.Is(err, prom.ErrPartial) { // some points are better than none
			return Graph{}, fmt.Errorf("query window %s: %w", w.Start.Format(time.RFC3339), err)
		}
		slices.SortFunc(got, func(a, b prom.Series) int {
			return strings.Compare(labelsKey(a.Labels), labelsKey(b.Labels))
		})
		wd := WindowData{Window: w, Total: len(got), Series: got}
		if len(got) > maxSeries {
			wd.Series = got[:maxSeries]
		}
		if g.Bound != "" {
			bound, err := q.QueryRange(ctx, g.BoundQuery, w.Start, w.End, w.Step)
			if err != nil && !errors.Is(err, prom.ErrPartial) {
				return Graph{}, fmt.Errorf("query threshold of window %s: %w", w.Start.Format(time.RFC3339), err)
			}
			if len(bound) == 1 && paired(c.match, got, bound[0]) {
				wd.Bound = bound[0].Points
			}
		}
		g.Windows = append(g.Windows, wd)
	}
	return g, nil
}
