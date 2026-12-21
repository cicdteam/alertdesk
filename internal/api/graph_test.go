// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/prom"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/store"
)

type querierStub struct {
	calls    int
	expr     string
	start    time.Time
	end      time.Time
	deadline time.Time
	series   []prom.Series
	err      error
}

func (q *querierStub) QueryRange(ctx context.Context, expr string, start, end time.Time, _ time.Duration) ([]prom.Series, error) {
	q.calls++
	q.expr, q.start, q.end = expr, start, end
	q.deadline, _ = ctx.Deadline()
	return q.series, q.err
}

// blockingQuerierStub holds every query until release is closed.
type blockingQuerierStub struct {
	mu      sync.Mutex
	calls   int
	entered chan struct{}
	release chan struct{}
}

func (q *blockingQuerierStub) QueryRange(context.Context, string, time.Time, time.Time, time.Duration) ([]prom.Series, error) {
	q.mu.Lock()
	q.calls++
	first := q.calls == 1
	q.mu.Unlock()
	if first {
		close(q.entered)
	}
	<-q.release
	return []prom.Series{{Labels: map[string]string{"pod": "a"}}}, nil
}

var (
	graphNow    = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	graphStarts = graphNow.Add(-time.Hour)
)

func graphRule(t *testing.T) json.RawMessage {
	t.Helper()
	return graphRuleExpr(t, "up > 1")
}

func graphRuleExpr(t *testing.T, expr string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(series.AlertRule{Name: "HighLoad", Expr: expr, SeriesLabels: map[string]string{"pod": "a"}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func storedGraph(t *testing.T, query string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(series.Graph{Query: query, Windows: []series.WindowData{{Series: []prom.Series{{Labels: map[string]string{"pod": "a"}}}, Total: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func graphReader(t *testing.T) *readerFake {
	return &readerFake{
		alert:   store.Alert{Cluster: "c1", StartsAt: graphStarts},
		metrics: store.AlertMetrics{Status: store.MetricsOK, Rule: graphRule(t), Fire: storedGraph(t, "fire")},
	}
}

type graphBody struct {
	Status string
	Reason string
	Source string
	Rule   *series.AlertRule
	Firing map[string]string
	Graph  series.Graph
}

func getGraph(t *testing.T, r *readerFake, q *querierStub) (graphBody, int) {
	t.Helper()
	d := api.Deps{Now: func() time.Time { return graphNow }}
	if q != nil {
		d.Queriers = map[string]series.Querier{"c1": q}
	}
	w := serveDeps(t, r, d, "GET", "/api/v1/alerts/5/graph")
	var b graphBody
	if w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
	}
	return b, w.Code
}

func TestGraphLive(t *testing.T) {
	q := &querierStub{series: []prom.Series{{Labels: map[string]string{"pod": "a"}}}}
	r := graphReader(t)
	b, code := getGraph(t, r, q)
	if code != 200 || b.Status != "ok" || b.Source != "live" {
		t.Fatalf("got %d %+v", code, b)
	}
	if want := series.Filter("up", map[string]string{"pod": "a"}); q.expr != want {
		t.Errorf("expr = %q, want %q", q.expr, want)
	}
	if w := series.Windows(graphStarts, time.Time{}, graphNow)[0]; !q.start.Equal(w.Start) || !q.end.Equal(w.End) {
		t.Errorf("window = %v-%v, want %v-%v", q.start, q.end, w.Start, w.End)
	}
	if b.Firing["start"] == "" || b.Firing["end"] != "" {
		t.Errorf("firing = %v", b.Firing)
	}
}

func newGraphServer(t *testing.T, r *readerFake, d api.Deps) func(target string) {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux, &config.Config{}, r, d)
	return func(target string) {
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", target, nil))
	}
}

func TestGraphCachedWithinRegister(t *testing.T) {
	q := &querierStub{series: []prom.Series{{Labels: map[string]string{"pod": "a"}}}}
	r := graphReader(t)
	now := graphNow
	h := newGraphServer(t, r, api.Deps{Now: func() time.Time { return now }, Queriers: map[string]series.Querier{"c1": q}})
	h("/api/v1/alerts/5/graph")
	now = now.Add(29 * time.Second)
	h("/api/v1/alerts/5/graph")
	if q.calls != 1 {
		t.Fatalf("calls = %d, want 1", q.calls)
	}
	now = now.Add(2 * time.Second)
	h("/api/v1/alerts/5/graph")
	if q.calls != 2 {
		t.Errorf("calls after expiry = %d, want 2", q.calls)
	}
}

func TestGraphFallsBackToStoredPoints(t *testing.T) {
	r := graphReader(t)
	b, _ := getGraph(t, r, &querierStub{err: errors.New("boom")})
	if b.Source != "snapshot" || b.Status != "ok" || !strings.HasPrefix(b.Reason, "tsdb:") {
		t.Fatalf("got %+v", b)
	}
	if b.Graph.Query != "fire" {
		t.Errorf("graph query = %q, want fire", b.Graph.Query)
	}

	r.metrics.Tail = storedGraph(t, "tail")
	b, _ = getGraph(t, r, &querierStub{})
	if b.Source != "snapshot" || b.Graph.Query != "tail" || b.Reason != "no data in the TSDB for this window" {
		t.Errorf("got %+v", b)
	}

	r.metrics.Tail, r.metrics.Fire = nil, nil
	b, _ = getGraph(t, r, &querierStub{})
	if b.Status != "failed" || b.Reason == "" || b.Rule == nil {
		t.Errorf("nothing stored: got %+v, want failed with the rule", b)
	}
}

func TestGraphNoSeriesKeepsRuleAndReason(t *testing.T) {
	r := graphReader(t)
	r.metrics = store.AlertMetrics{Status: store.MetricsNoSeries, Rule: graphRule(t), Reason: "no series matched up"}
	b, _ := getGraph(t, r, &querierStub{})
	if b.Status != "no_series" || b.Reason != "no series matched up" || b.Rule == nil || b.Rule.Name != "HighLoad" || b.Firing == nil {
		t.Errorf("got %+v, want no_series with the stored reason and the rule", b)
	}
}

func TestGraphFailedWithRuleTriesLive(t *testing.T) {
	r := graphReader(t)
	r.metrics = store.AlertMetrics{Status: store.MetricsFailed, Rule: graphRule(t), Reason: "tsdb down"}
	q := &querierStub{series: []prom.Series{{Labels: map[string]string{"pod": "a"}}}}
	b, _ := getGraph(t, r, q)
	if b.Status != "ok" || b.Source != "live" || b.Rule == nil {
		t.Errorf("got %+v, want a live graph", b)
	}
}

func TestGraphRefusedRule(t *testing.T) {
	r := graphReader(t)
	r.metrics = store.AlertMetrics{Status: store.MetricsFailed, Rule: graphRuleExpr(t, "rate(x[30d]) > 1"), Reason: "graph refused: window"}
	q := &querierStub{}
	b, _ := getGraph(t, r, q)
	if q.calls != 0 {
		t.Errorf("calls = %d, want 0", q.calls)
	}
	if b.Status != "failed" || b.Reason != "graph refused: window" || b.Rule == nil {
		t.Errorf("got %+v, want failed with the rule and the refusal", b)
	}
}

func TestGraphNoQuerier(t *testing.T) {
	b, _ := getGraph(t, graphReader(t), nil)
	if b.Source != "snapshot" || b.Reason != "no metrics source" || b.Graph.Query != "fire" {
		t.Errorf("got %+v", b)
	}
}

func TestGraphStatuses(t *testing.T) {
	r := graphReader(t)
	r.metricsErr = store.ErrNotFound
	if b, _ := getGraph(t, r, nil); b.Status != "pending" {
		t.Errorf("no row: %+v", b)
	}
	r.metricsErr = nil
	r.metrics = store.AlertMetrics{Status: store.MetricsNoRule, Reason: "rule not found"}
	if b, _ := getGraph(t, r, nil); b.Status != "no_rule" || b.Reason != "rule not found" {
		t.Errorf("no_rule: %+v", b)
	}
	r.metrics = store.AlertMetrics{Status: store.MetricsOK}
	if b, _ := getGraph(t, r, nil); b.Status != "failed" || b.Reason != "no rule stored" {
		t.Errorf("ok without rule: %+v", b)
	}
	r.alertErr = store.ErrNotFound
	if _, code := getGraph(t, r, nil); code != 404 {
		t.Errorf("unknown alert = %d, want 404", code)
	}
}

// An alert without a metrics row waits for one only while the capture may
// still enqueue it: while it fires, or for 15 minutes after it ends, active.
// Otherwise the answer is final, no graph and why, so the card stops asking.
func TestGraphWithoutRow(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     store.Status
		state      string
		ended      time.Duration // before now
		wantStatus string
		wantReason string
	}{
		{name: "firing", status: store.StatusFiring, state: "active", wantStatus: "pending"},
		{name: "firing silenced", status: store.StatusFiring, state: "suppressed", wantStatus: "pending"},
		{name: "just resolved", status: store.StatusResolved, state: "active", ended: 10 * time.Minute, wantStatus: "pending"},
		{
			name: "resolved long before", status: store.StatusResolved, state: "active", ended: 20 * time.Minute,
			wantStatus: "ok", wantReason: "not captured: ended over 15m before the capture ran",
		},
		{
			name: "resolved silenced", status: store.StatusResolved, state: "suppressed", ended: time.Minute,
			wantStatus: "ok", wantReason: "not captured: suppressed until it resolved",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := graphReader(t)
			r.metricsErr = store.ErrNotFound
			r.alert.Status, r.alert.State = tc.status, tc.state
			if tc.status == store.StatusResolved {
				r.alert.EndsAt = graphNow.Add(-tc.ended)
			}
			b, _ := getGraph(t, r, &querierStub{})
			if b.Status != tc.wantStatus || b.Reason != tc.wantReason || b.Source != "" || b.Rule != nil {
				t.Errorf("graph of %s alert without a row = %+v, want status %q, reason %q and nothing else",
					tc.name, b, tc.wantStatus, tc.wantReason)
			}
		})
	}
}

func TestGraphResponseOmitsEnd(t *testing.T) {
	r := graphReader(t)
	r.alert.EndsAt = graphNow.Add(-30 * time.Minute)
	b, _ := getGraph(t, r, &querierStub{})
	if diff := cmp.Diff(graphStarts.Format(time.RFC3339), b.Firing["start"]); diff != "" {
		t.Errorf("start (-want +got):\n%s", diff)
	}
	if b.Firing["end"] == "" {
		t.Errorf("firing = %v, want end", b.Firing)
	}
}

func TestGraphHasDeadlineBelowWriteTimeout(t *testing.T) {
	q := &querierStub{series: []prom.Series{{Labels: map[string]string{"pod": "a"}}}}
	getGraph(t, graphReader(t), q)
	// The handler started before now, so its deadline is at most now+50s.
	if limit := time.Now().Add(50 * time.Second); q.deadline.IsZero() || q.deadline.After(limit) {
		t.Errorf("query deadline = %v, want at most %v", q.deadline, limit)
	}
}

func TestGraphConcurrentMissesQueryOnce(t *testing.T) {
	q := &blockingQuerierStub{entered: make(chan struct{}), release: make(chan struct{})}
	h := newGraphServer(t, graphReader(t), api.Deps{Now: func() time.Time { return graphNow }, Queriers: map[string]series.Querier{"c1": q}})
	var wg sync.WaitGroup
	wg.Go(func() { h("/api/v1/alerts/5/graph") })
	<-q.entered
	for range 4 {
		wg.Go(func() { h("/api/v1/alerts/5/graph") })
	}
	time.Sleep(50 * time.Millisecond) // let the late viewers reach the in-flight query
	close(q.release)
	wg.Wait()
	if q.calls != 1 {
		t.Errorf("calls = %d, want 1 for 5 concurrent viewers", q.calls)
	}
}
