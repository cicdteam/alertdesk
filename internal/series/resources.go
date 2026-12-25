// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cicdteam/alertdesk/internal/prom"
)

// minResourceStep is a common scrape interval of container metrics: a finer
// step would mostly repeat samples.
const minResourceStep = 30 * time.Second

// resourceQueries take the selector as %[1]s; their order is that of gridded.
var resourceQueries = [...]struct{ name, expr string }{
	{"memory", `max by (pod, container) (container_memory_working_set_bytes{%[1]s})`},
	{"cpu", `max by (pod, container) (rate(container_cpu_usage_seconds_total{%[1]s}[5m]))`},
	{"throttling", `sum by (pod, container) (increase(container_cpu_cfs_throttled_periods_total{%[1]s}[5m]))` +
		` / sum by (pod, container) (increase(container_cpu_cfs_periods_total{%[1]s}[5m]))`},
}

// gridded is the answers to resourceQueries in one window, on its grid.
type gridded [len(resourceQueries)]map[Line][]*float64

// Line is one container of a pod; Container "" stands for every container of it.
type Line struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
}

// ResourceWindow holds the values of every line at Start, Start+Step, ...;
// nil where a line has none. The first index is that of Resources.Lines.
type ResourceWindow struct {
	Start      int64        `json:"start"` // unix seconds
	End        int64        `json:"end"`
	Step       int64        `json:"step"`       // seconds
	Memory     [][]*float64 `json:"memory"`     // bytes, working set
	CPU        [][]*float64 `json:"cpu"`        // cores
	Throttling [][]*float64 `json:"throttling"` // 0-1, share of CFS periods
}

// Resources is the memory, CPU and CPU throttling of containers. A line
// without a value in any window is left out of Lines.
type Resources struct {
	Lines   []Line           `json:"lines"`
	Total   int              `json:"total"`            // lines before the cut to 5, and wanted ones not queried
	Failed  []string         `json:"failed,omitempty"` // "memory", "cpu", "throttling"
	Windows []ResourceWindow `json:"windows"`
	// Partial tells that the TSDB marked an answer as partial: ask again later.
	Partial bool `json:"-"`
}

// FetchResources queries the resources of the first 5 wanted lines in every
// window. A metric whose query fails, or that is not finished at the deadline of
// ctx, is named in Failed, logged and not queried again; it is an error only when
// no query was answered. A timeout before any answer is that error at once.
func FetchResources(ctx context.Context, q Querier, namespace string, want []Line, wins []Window) (Resources, error) {
	if len(wins) == 0 {
		return Resources{}, errors.New("no window")
	}
	queried := want[:min(len(want), maxSeries)]
	sel := resourceSelector(namespace, queried)

	res := Resources{Lines: []Line{}, Windows: make([]ResourceWindow, len(wins))}
	data := make([]gridded, len(wins))
	var errs []error // of res.Failed
	answered := false
	for i, win := range wins {
		w := resourceWindow(win)
		res.Windows[i] = w
		for j, rq := range resourceQueries {
			if slices.Contains(res.Failed, rq.name) {
				continue
			}
			got, err := queryWindow(ctx, q, fmt.Sprintf(rq.expr, sel), w)
			if errors.Is(ctx.Err(), context.Canceled) {
				return Resources{}, ctx.Err()
			}
			if errors.Is(err, prom.ErrPartial) {
				res.Partial, err = true, nil
			}
			if !answered && errors.Is(err, context.DeadlineExceeded) {
				return Resources{}, fmt.Errorf("query %s: %w", rq.name, err) // it hangs: so would the others
			}
			if err != nil {
				res.Failed = append(res.Failed, rq.name)
				errs = append(errs, err)
				continue
			}
			answered = true
			data[i][j] = onGrid(got, w)
		}
	}
	if !answered {
		return Resources{}, fmt.Errorf("query %s: %w", res.Failed[0], errs[0])
	}
	for i, name := range res.Failed {
		slog.Warn("querying pod resources", "namespace", namespace, "metric", name, "err", errs[i])
	}

	lines := withFound(queried, data)
	res.Total = len(lines) + len(want) - len(queried)
	for _, l := range lines[:min(len(lines), maxSeries)] {
		if hasValue(data, l) {
			res.Lines = append(res.Lines, l)
		}
	}
	for i := range res.Windows {
		w := &res.Windows[i]
		w.Memory = rows(data[i][0], res.Lines, w)
		w.CPU = rows(data[i][1], res.Lines, w)
		w.Throttling = rows(data[i][2], res.Lines, w)
	}
	return res, nil
}

// queryWindow queries expr on the grid of w; past the deadline nothing is sent.
func queryWindow(ctx context.Context, q Querier, expr string, w ResourceWindow) ([]prom.Series, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return q.QueryRange(ctx, expr, time.Unix(w.Start, 0), time.Unix(w.End, 0), time.Duration(w.Step)*time.Second)
}

// resourceSelector matches the pods and containers of want, or any container
// unless every line names its own. It also matches pairs that are not in want.
func resourceSelector(namespace string, want []Line) string {
	var pods, containers []string
	for _, l := range want {
		if p := regexp.QuoteMeta(l.Pod); !slices.Contains(pods, p) {
			pods = append(pods, p)
		}
		if c := regexp.QuoteMeta(l.Container); !slices.Contains(containers, c) {
			containers = append(containers, c)
		}
	}
	sel := "namespace=" + strconv.Quote(namespace) + ",pod=~" + strconv.Quote(strings.Join(pods, "|"))
	if slices.Contains(containers, "") {
		// The cgroup of the whole pod has no container, that of its sandbox is POD.
		return sel + `,container!="",container!="POD"`
	}
	return sel + ",container=~" + strconv.Quote(strings.Join(containers, "|"))
}

// resourceWindow is the grid of w. Its ends are floored to a multiple of the
// step: a point after now would repeat the last sample.
func resourceWindow(w Window) ResourceWindow {
	step := int64(max(w.Step, minResourceStep) / time.Second)
	start, end := w.Start.Unix(), w.End.Unix()
	start -= start % step
	end -= end % step
	if start == end {
		start -= step // the client refuses an empty range: widen to one step
	}
	return ResourceWindow{Start: start, End: end, Step: step}
}

// points is the number of points on the grid of w.
func (w *ResourceWindow) points() int64 {
	return (w.End-w.Start)/w.Step + 1
}

// onGrid puts the values of every series on the grid of w, with the 4
// significant digits a graph can show.
func onGrid(got []prom.Series, w ResourceWindow) map[Line][]*float64 {
	out := make(map[Line][]*float64, len(got))
	for _, s := range got {
		row := make([]*float64, w.points())
		for _, p := range s.Points {
			i := math.Round((p[0] - float64(w.Start)) / float64(w.Step))
			if i < 0 || i >= float64(len(row)) {
				continue
			}
			v, _ := strconv.ParseFloat(strconv.FormatFloat(p[1], 'g', 4, 64), 64) // its own output parses
			row[int(i)] = &v
		}
		out[Line{Pod: s.Labels["pod"], Container: s.Labels["container"]}] = row
	}
	return out
}

// withFound replaces every line without a container by the containers data has
// for its pod, sorted by name.
func withFound(want []Line, data []gridded) []Line {
	found := map[string][]string{}
	for _, g := range data {
		for _, m := range g {
			for l := range m {
				if !slices.Contains(found[l.Pod], l.Container) {
					found[l.Pod] = append(found[l.Pod], l.Container)
				}
			}
		}
	}
	var out []Line
	for _, l := range want {
		if l.Container != "" {
			out = append(out, l)
			continue
		}
		slices.Sort(found[l.Pod])
		for _, c := range found[l.Pod] {
			out = append(out, Line{Pod: l.Pod, Container: c})
		}
	}
	return out
}

// hasValue reports whether l has a value of any resource in any window.
func hasValue(data []gridded, l Line) bool {
	for _, g := range data {
		for _, m := range g {
			if slices.ContainsFunc(m[l], func(v *float64) bool { return v != nil }) {
				return true
			}
		}
	}
	return false
}

// rows is the values of lines in their order, all nil for a line m has not.
func rows(m map[Line][]*float64, lines []Line, w *ResourceWindow) [][]*float64 {
	out := make([][]*float64, len(lines))
	for i, l := range lines {
		out[i] = m[l]
		if out[i] == nil {
			out[i] = make([]*float64, w.points())
		}
	}
	return out
}
