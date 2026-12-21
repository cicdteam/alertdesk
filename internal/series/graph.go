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
}

// Graph is stored as alert_metrics.fire / .tail, and served live.
type Graph struct {
	Query     string       `json:"query"`
	Op        string       `json:"op,omitempty"`
	Threshold *float64     `json:"threshold,omitempty"`
	Windows   []WindowData `json:"windows"`
	TakenAt   time.Time    `json:"taken_at"`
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

// Fetch queries every window for the rule's left side filtered to the alert's series.
// It returns ErrRefused, sending nothing, for a rule that check refuses; a rule
// window over 1h raises the step to at least a tenth of that window. The rule
// is checked again at the step sent, so a window given in steps ("[Ni]"),
// which grows with the step, stays within the cap.
func Fetch(ctx context.Context, q Querier, r AlertRule, wins []Window, now time.Time) (Graph, error) {
	if len(wins) == 0 {
		return Graph{}, errors.New("no window")
	}
	var minStep time.Duration
	for _, w := range wins {
		ruleWin, err := check(r.Expr, w.Step)
		if err != nil {
			return Graph{}, err
		}
		if ruleWin > longRuleWindow {
			minStep = max(minStep, (ruleWin/10 + time.Second - 1).Truncate(time.Second))
		}
	}
	for _, w := range wins {
		if _, err := check(r.Expr, max(w.Step, minStep)); err != nil {
			return Graph{}, err
		}
	}
	left, op, th, ok := Split(r.Expr)
	g := Graph{Query: Filter(left, r.SeriesLabels), TakenAt: now}
	if ok {
		g.Op, g.Threshold = op, &th
	}
	for _, w := range wins {
		w.Step = max(w.Step, minStep)
		if start := w.End.Add(-w.Step); start.Before(w.Start) {
			w.Start = start // the client refuses a step over the span: widen to one step
		}
		got, err := q.QueryRange(ctx, g.Query, w.Start, w.End, w.Step)
		if err != nil {
			return Graph{}, fmt.Errorf("query window %s: %w", w.Start.Format(time.RFC3339), err)
		}
		slices.SortFunc(got, func(a, b prom.Series) int {
			return strings.Compare(labelsKey(a.Labels), labelsKey(b.Labels))
		})
		wd := WindowData{Window: w, Total: len(got), Series: got}
		if len(got) > maxSeries {
			wd.Series = got[:maxSeries]
		}
		g.Windows = append(g.Windows, wd)
	}
	return g, nil
}
