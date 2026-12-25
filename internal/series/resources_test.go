// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/prom"
)

const (
	memoryMetric     = "container_memory_working_set_bytes"
	cpuMetric        = "container_cpu_usage_seconds_total"
	throttlingMetric = "container_cpu_cfs_throttled_periods_total"
)

// resourcesFake answers each query with the series of the metric it names.
type resourcesFake struct {
	answers map[string][]prom.Series
	fail    map[string]error
	exprs   []string
	windows []Window
}

func (q *resourcesFake) QueryRange(_ context.Context, expr string, start, end time.Time, step time.Duration) ([]prom.Series, error) {
	q.exprs = append(q.exprs, expr)
	q.windows = append(q.windows, Window{Start: start.UTC(), End: end.UTC(), Step: step})
	for _, m := range []string{memoryMetric, cpuMetric, throttlingMetric} {
		if strings.Contains(expr, m) {
			return q.answers[m], q.fail[m]
		}
	}
	return nil, fmt.Errorf("unexpected query %s", expr)
}

var resourcesStart = time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)

// hourWindow is an hour from resourcesStart, with a step below the least one.
func hourWindow() Window {
	return Window{Start: resourcesStart, End: resourcesStart.Add(time.Hour), Step: 10 * time.Second}
}

// containerSeries has one point, sec seconds after resourcesStart.
func containerSeries(pod, container string, sec, value float64) prom.Series {
	return prom.Series{
		Labels: map[string]string{"pod": pod, "container": container},
		Points: [][2]float64{{float64(resourcesStart.Unix()) + sec, value}},
	}
}

func fetchResources(t *testing.T, q Querier, want []Line, wins ...Window) Resources {
	t.Helper()
	got, err := FetchResources(context.Background(), q, "shop", want, wins)
	if err != nil {
		t.Fatalf("FetchResources(%v) = %v", want, err)
	}
	return got
}

// valuesAt is the values of line i by their index on the grid.
func valuesAt(rows [][]*float64, i int) map[int]float64 {
	got := map[int]float64{}
	for j, v := range rows[i] {
		if v != nil {
			got[j] = *v
		}
	}
	return got
}

func TestFetchResourcesQueries(t *testing.T) {
	q := &resourcesFake{}
	w := Window{Start: resourcesStart.Add(10 * time.Second), End: resourcesStart.Add(time.Hour + 10*time.Second), Step: 10 * time.Second}
	got := fetchResources(t, q, []Line{{"api-1", "app"}, {"api.2", "app"}}, w)

	const s = `namespace="shop",pod=~"api-1|api\\.2",container=~"app"`
	wantExprs := []string{
		`max by (pod, container) (container_memory_working_set_bytes{` + s + `})`,
		`max by (pod, container) (rate(container_cpu_usage_seconds_total{` + s + `}[5m]))`,
		`sum by (pod, container) (increase(container_cpu_cfs_throttled_periods_total{` + s + `}[5m])) / sum by (pod, container) (increase(container_cpu_cfs_periods_total{` + s + `}[5m]))`,
	}
	if diff := cmp.Diff(wantExprs, q.exprs); diff != "" {
		t.Errorf("queries mismatch (-want +got):\n%s", diff)
	}
	sent := Window{Start: resourcesStart, End: resourcesStart.Add(time.Hour), Step: 30 * time.Second}
	if diff := cmp.Diff([]Window{sent, sent, sent}, q.windows); diff != "" {
		t.Errorf("windows mismatch (-want +got):\n%s", diff)
	}
	if rw := got.Windows[0]; rw.Start != sent.Start.Unix() || rw.End != sent.End.Unix() || rw.Step != 30 {
		t.Errorf("window = %d-%d step %d, want %d-%d step 30", rw.Start, rw.End, rw.Step, sent.Start.Unix(), sent.End.Unix())
	}
}

// A long window keeps its own step, and its grid is of that step.
func TestFetchResourcesKeepsLongStep(t *testing.T) {
	q := &resourcesFake{}
	fetchResources(t, q, []Line{{"api-1", "app"}},
		Window{Start: resourcesStart, End: resourcesStart.Add(6 * time.Hour), Step: 44 * time.Second})
	w := q.windows[0]
	if w.Step != 44*time.Second || w.Start.Unix()%44 != 0 || w.End.Unix()%44 != 0 {
		t.Errorf("sent %v, want step 44s and both ends a multiple of it", w)
	}
	if w.Start.After(resourcesStart) || w.End.After(resourcesStart.Add(6*time.Hour)) {
		t.Errorf("sent %v, want both ends floored", w)
	}
}

// The client refuses an empty range: a window under a step is widened to one.
func TestFetchResourcesShortWindow(t *testing.T) {
	q := &resourcesFake{}
	fetchResources(t, q, []Line{{"api-1", "app"}},
		Window{Start: resourcesStart.Add(5 * time.Second), End: resourcesStart.Add(20 * time.Second), Step: 10 * time.Second})
	want := Window{Start: resourcesStart.Add(-30 * time.Second), End: resourcesStart, Step: 30 * time.Second}
	if diff := cmp.Diff(want, q.windows[0]); diff != "" {
		t.Errorf("window mismatch (-want +got):\n%s", diff)
	}
}

func TestFetchResourcesAnyContainer(t *testing.T) {
	q := &resourcesFake{answers: map[string][]prom.Series{
		memoryMetric: {containerSeries("api-1", "proxy", 0, 2), containerSeries("api-1", "app", 0, 1)},
		cpuMetric:    {containerSeries("api-1", "app", 0, 3), containerSeries("api-1", "proxy", 0, 4)},
	}}
	got := fetchResources(t, q, []Line{{"api-1", ""}}, hourWindow())
	if want := `{namespace="shop",pod=~"api-1",container!="",container!="POD"}`; !strings.Contains(q.exprs[0], want) {
		t.Errorf("query = %s, want it with %s", q.exprs[0], want)
	}
	if diff := cmp.Diff([]Line{{"api-1", "app"}, {"api-1", "proxy"}}, got.Lines); diff != "" {
		t.Errorf("Lines mismatch (-want +got):\n%s", diff)
	}
	if got.Total != 2 {
		t.Errorf("Total = %d, want 2", got.Total)
	}
	w := got.Windows[0]
	for i, want := range []struct{ memory, cpu float64 }{{1, 3}, {2, 4}} {
		if m, c := valuesAt(w.Memory, i)[0], valuesAt(w.CPU, i)[0]; m != want.memory || c != want.cpu {
			t.Errorf("line %d: memory %v, cpu %v, want %v and %v", i, m, c, want.memory, want.cpu)
		}
	}
}

// The found containers take the place of their pod among the named lines.
func TestFetchResourcesAnyContainerInPlace(t *testing.T) {
	q := &resourcesFake{answers: map[string][]prom.Series{memoryMetric: {
		containerSeries("c", "web", 0, 1), containerSeries("b", "proxy", 0, 1), containerSeries("b", "app", 0, 1),
		containerSeries("a", "web", 0, 1), containerSeries("a", "proxy", 0, 1),
	}}}
	got := fetchResources(t, q, []Line{{"c", "web"}, {"b", ""}, {"a", "web"}}, hourWindow())
	if diff := cmp.Diff([]Line{{"c", "web"}, {"b", "app"}, {"b", "proxy"}, {"a", "web"}}, got.Lines); diff != "" {
		t.Errorf("Lines mismatch (-want +got):\n%s", diff)
	}
	if got.Total != 4 {
		t.Errorf("Total = %d, want 4", got.Total)
	}
}

func TestFetchResourcesCut(t *testing.T) {
	var named []Line
	var pods, containers []prom.Series
	for i := range 7 {
		named = append(named, Line{fmt.Sprintf("p%d", i), "app"})
		pods = append(pods, containerSeries(fmt.Sprintf("p%d", i), "app", 0, 1))
		containers = append(containers, containerSeries("p", fmt.Sprintf("c%d", i), 0, 1))
	}

	q := &resourcesFake{answers: map[string][]prom.Series{memoryMetric: pods}}
	got := fetchResources(t, q, named, hourWindow())
	if want := `pod=~"p0|p1|p2|p3|p4",`; !strings.Contains(q.exprs[0], want) {
		t.Errorf("query = %s, want it with %s", q.exprs[0], want)
	}
	if got.Total != 7 || len(got.Lines) != 5 {
		t.Errorf("7 named lines: Total = %d, len(Lines) = %d, want 7 and 5", got.Total, len(got.Lines))
	}

	q = &resourcesFake{answers: map[string][]prom.Series{memoryMetric: containers}}
	got = fetchResources(t, q, []Line{{"p", ""}}, hourWindow())
	if got.Total != 7 || len(got.Lines) != 5 {
		t.Errorf("7 containers found: Total = %d, len(Lines) = %d, want 7 and 5", got.Total, len(got.Lines))
	}
}

// A snapshot can hold 50 pods: those after the fifth are counted, not queried.
func TestFetchResourcesCutBeforeQueries(t *testing.T) {
	var want []Line
	var found []prom.Series
	for i := range 7 {
		pod := fmt.Sprintf("p%d", i)
		want = append(want, Line{pod, ""})
		found = append(found, containerSeries(pod, "app", 0, 1), containerSeries(pod, "proxy", 0, 1))
	}
	want[1].Container = "app"
	// Only the queried pods answer: p1 named, 4 others of 2 containers.
	q := &resourcesFake{answers: map[string][]prom.Series{memoryMetric: found[:10]}}
	got := fetchResources(t, q, want, hourWindow())
	if sel := `pod=~"p0|p1|p2|p3|p4",container!=""`; !strings.Contains(q.exprs[0], sel) {
		t.Errorf("query = %s, want it with %s", q.exprs[0], sel)
	}
	if got.Total != 9+2 {
		t.Errorf("Total = %d, want 9 found and 2 not queried", got.Total)
	}
	wantLines := []Line{{"p0", "app"}, {"p0", "proxy"}, {"p1", "app"}, {"p2", "app"}, {"p2", "proxy"}}
	if diff := cmp.Diff(wantLines, got.Lines); diff != "" {
		t.Errorf("Lines mismatch (-want +got):\n%s", diff)
	}
}

// The matchers of pods and containers also select pairs nobody asked for.
func TestFetchResourcesDropsForeignPairs(t *testing.T) {
	q := &resourcesFake{answers: map[string][]prom.Series{memoryMetric: {
		containerSeries("a", "app", 0, 1), containerSeries("a", "web", 0, 2), containerSeries("b", "web", 0, 3),
	}}}
	got := fetchResources(t, q, []Line{{"a", "app"}, {"b", "web"}}, hourWindow())
	if diff := cmp.Diff([]Line{{"a", "app"}, {"b", "web"}}, got.Lines); diff != "" {
		t.Errorf("Lines mismatch (-want +got):\n%s", diff)
	}
	if n := len(got.Windows[0].Memory); n != 2 {
		t.Errorf("len(Memory) = %d, want 2", n)
	}
}

// Values stay with their line when one before it is left out, in every window.
func TestFetchResourcesLeavesOutLinesWithoutData(t *testing.T) {
	q := &resourcesFake{answers: map[string][]prom.Series{
		memoryMetric: {containerSeries("b", "app", 0, 2), {Labels: map[string]string{"pod": "a", "container": "app"}}},
		cpuMetric:    {containerSeries("c", "app", 3660, 3)}, // in the second window only
	}}
	second := hourWindow()
	second.Start, second.End = second.End, second.End.Add(time.Hour)
	got := fetchResources(t, q, []Line{{"a", "app"}, {"b", "app"}, {"c", "app"}}, hourWindow(), second)
	if diff := cmp.Diff([]Line{{"b", "app"}, {"c", "app"}}, got.Lines); diff != "" {
		t.Errorf("Lines mismatch (-want +got):\n%s", diff)
	}
	if got.Total != 3 {
		t.Errorf("Total = %d, want 3", got.Total)
	}
	for i, w := range got.Windows {
		for name, rows := range map[string][][]*float64{"memory": w.Memory, "cpu": w.CPU, "throttling": w.Throttling} {
			if len(rows) != 2 || len(rows[0]) != 121 || len(rows[1]) != 121 {
				t.Fatalf("window %d: %s is not 2 lines of 121 values", i, name)
			}
		}
	}
	if diff := cmp.Diff(map[int]float64{0: 2}, valuesAt(got.Windows[0].Memory, 0)); diff != "" {
		t.Errorf("memory of b mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[int]float64{2: 3}, valuesAt(got.Windows[1].CPU, 1)); diff != "" {
		t.Errorf("cpu of c mismatch (-want +got):\n%s", diff)
	}
}

func TestFetchResourcesSnapsToGrid(t *testing.T) {
	s := containerSeries("a", "app", 7, 123456789)
	start := float64(resourcesStart.Unix())
	s.Points = append(s.Points, [2]float64{start + 37, 0.123456}, [2]float64{start + 3640, 5}, [2]float64{start - 40, 6})
	q := &resourcesFake{answers: map[string][]prom.Series{memoryMetric: {s}}}
	got := fetchResources(t, q, []Line{{"a", "app"}}, hourWindow())
	if n := len(got.Windows[0].Memory[0]); n != 121 {
		t.Errorf("len(Memory[0]) = %d, want 121", n)
	}
	if diff := cmp.Diff(map[int]float64{0: 123500000, 1: 0.1235}, valuesAt(got.Windows[0].Memory, 0)); diff != "" {
		t.Errorf("values mismatch (-want +got):\n%s", diff)
	}
}

func TestFetchResourcesPartial(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	boom := errors.New("boom")
	line := []prom.Series{containerSeries("a", "app", 0, 1)}
	q := &resourcesFake{
		answers: map[string][]prom.Series{memoryMetric: line, throttlingMetric: line},
		fail:    map[string]error{cpuMetric: boom},
	}
	got := fetchResources(t, q, []Line{{"a", "app"}}, hourWindow(), hourWindow())
	if diff := cmp.Diff([]string{"cpu"}, got.Failed); diff != "" {
		t.Errorf("Failed mismatch (-want +got):\n%s", diff)
	}
	if len(q.exprs) != 5 {
		t.Errorf("%d queries, want 5", len(q.exprs))
	}
	for i, w := range got.Windows {
		if len(valuesAt(w.Memory, 0)) != 1 || len(valuesAt(w.Throttling, 0)) != 1 || len(valuesAt(w.CPU, 0)) != 0 {
			t.Errorf("window %d: want a value of memory and throttling and none of cpu", i)
		}
	}
	// Failed has only the name: the reason is in the log, once.
	if n := strings.Count(log.String(), "\n"); n != 1 {
		t.Errorf("%d log lines, want 1:\n%s", n, log.String())
	}
	for _, want := range []string{"level=WARN", "namespace=shop", "metric=cpu", "err=boom"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("log = %s, want it with %s", log.String(), want)
		}
	}

	log.Reset()
	first := errors.New("first")
	q = &resourcesFake{fail: map[string]error{memoryMetric: first, cpuMetric: boom, throttlingMetric: boom}}
	if _, err := FetchResources(context.Background(), q, "shop", []Line{{"a", "app"}}, []Window{hourWindow()}); !errors.Is(err, first) {
		t.Errorf("FetchResources() with every query failed = %v, want wrapping that of memory", err)
	}
	if log.Len() != 0 {
		t.Errorf("log = %s, want none: the error is returned", log.String())
	}
}

// A TSDB that hangs is told after one query: each other would take its timeout too.
func TestFetchResourcesTimeout(t *testing.T) {
	boom, timeout := errors.New("boom"), fmt.Errorf("prom: %w", context.DeadlineExceeded)
	for _, tc := range []struct {
		name        string
		fail        map[string]error
		wantErr     error
		wantFailed  []string
		wantQueries int
	}{
		{name: "the first query", fail: map[string]error{memoryMetric: timeout}, wantErr: context.DeadlineExceeded, wantQueries: 1},
		{name: "after one that failed", fail: map[string]error{memoryMetric: boom, cpuMetric: timeout}, wantErr: context.DeadlineExceeded, wantQueries: 2},
		{name: "after one that was answered", fail: map[string]error{cpuMetric: timeout}, wantFailed: []string{"cpu"}, wantQueries: 3},
		{name: "another error", fail: map[string]error{memoryMetric: boom}, wantFailed: []string{"memory"}, wantQueries: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &resourcesFake{fail: tc.fail}
			got, err := FetchResources(context.Background(), q, "shop", []Line{{"a", "app"}}, []Window{hourWindow()})
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("FetchResources() error = %v, want %v", err, tc.wantErr)
			}
			if diff := cmp.Diff(tc.wantFailed, got.Failed); diff != "" {
				t.Errorf("Failed mismatch (-want +got):\n%s", diff)
			}
			if len(q.exprs) != tc.wantQueries {
				t.Errorf("%d queries, want %d", len(q.exprs), tc.wantQueries)
			}
		})
	}
}

func TestFetchResourcesErrors(t *testing.T) {
	want := []Line{{"a", "app"}}
	if _, err := FetchResources(context.Background(), &resourcesFake{}, "shop", want, nil); err == nil {
		t.Error("FetchResources() with no window: nil error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	q := &resourcesFake{fail: map[string]error{memoryMetric: errors.New("boom")}}
	if _, err := FetchResources(ctx, q, "shop", want, []Window{hourWindow()}); !errors.Is(err, context.Canceled) {
		t.Errorf("FetchResources() with ctx done = %v, want %v", err, context.Canceled)
	}
}

// slowFake answers its first queries as resourcesFake and lets the others wait
// for the end of their context.
type slowFake struct {
	resourcesFake
	answered int
}

func (q *slowFake) QueryRange(ctx context.Context, expr string, start, end time.Time, step time.Duration) ([]prom.Series, error) {
	if len(q.exprs) < q.answered {
		return q.resourcesFake.QueryRange(ctx, expr, start, end, step)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// A slow TSDB does not take away what it did answer.
func TestFetchResourcesDeadline(t *testing.T) {
	line := []prom.Series{containerSeries("a", "app", 0, 1)}
	for _, tc := range []struct {
		name       string
		answered   int // of 3 metrics in 2 windows
		wantFailed []string
		wantValues [2][3]int // by window: memory, cpu, throttling
	}{
		{name: "in the second window", answered: 4, wantFailed: []string{"cpu", "throttling"}, wantValues: [2][3]int{{1, 1, 1}, {1, 0, 0}}},
		{name: "in the first window", answered: 1, wantFailed: []string{"cpu", "throttling", "memory"}, wantValues: [2][3]int{{1, 0, 0}, {0, 0, 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				q := &slowFake{answered: tc.answered, resourcesFake: resourcesFake{answers: map[string][]prom.Series{
					memoryMetric: line, cpuMetric: line, throttlingMetric: line,
				}}}
				got, err := FetchResources(ctx, q, "shop", []Line{{"a", "app"}}, []Window{hourWindow(), hourWindow()})
				if err != nil {
					t.Fatalf("FetchResources() after %d answers = %v, want what arrived", tc.answered, err)
				}
				if diff := cmp.Diff(tc.wantFailed, got.Failed); diff != "" {
					t.Errorf("Failed mismatch (-want +got):\n%s", diff)
				}
				for i, w := range got.Windows {
					values := [3]int{len(valuesAt(w.Memory, 0)), len(valuesAt(w.CPU, 0)), len(valuesAt(w.Throttling, 0))}
					if values != tc.wantValues[i] {
						t.Errorf("window %d: %v values of memory, cpu and throttling, want %v", i, values, tc.wantValues[i])
					}
				}
			})
		})
	}
}

func TestFetchResourcesDeadlineErrors(t *testing.T) {
	fetch := func(ctx context.Context, answered int) error {
		_, err := FetchResources(ctx, &slowFake{answered: answered}, "shop", []Line{{"a", "app"}}, []Window{hourWindow()})
		return err
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := fetch(ctx, 0); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("FetchResources() without an answer = %v, want %v", err, context.DeadlineExceeded)
		}

		ctx, cancel = context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		if err := fetch(ctx, 1); !errors.Is(err, context.Canceled) {
			t.Errorf("FetchResources() cancelled after an answer = %v, want %v", err, context.Canceled)
		}
	})
}

func TestFetchResourcesNoData(t *testing.T) {
	got := fetchResources(t, &resourcesFake{}, []Line{{"a", "app"}}, hourWindow())
	if len(got.Lines) != 0 || got.Total != 1 {
		t.Errorf("Lines = %v, Total = %d, want none and 1", got.Lines, got.Total)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "null") {
		t.Errorf("json.Marshal() = %s, want no null", b)
	}
}

func TestFetchResourcesParses(t *testing.T) {
	q := &resourcesFake{}
	fetchResources(t, q, []Line{{"api.1", `a"b\`}}, hourWindow())
	fetchResources(t, q, []Line{{"api-1", ""}}, hourWindow())
	for _, expr := range q.exprs {
		if _, err := check(expr, 30*time.Second); err != nil {
			t.Errorf("check(%q) = %v", expr, err)
		}
	}
}
