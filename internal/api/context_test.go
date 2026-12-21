// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/screens"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/store"
)

// contextReads records the arguments of the card context reads.
type contextReads struct {
	nearbyOf                  store.Alert
	nearbyFrom, nearbyTo      time.Time
	nearbyLimit               int
	startedCluster            string
	startedFrom, startedTo    time.Time
	earlierOf, statsOf        store.Alert
	earlierLimit              int
	startsCluster, startsName string
	startsFrom, startsTo      time.Time
}

func (r *readerFake) Nearby(_ context.Context, a store.Alert, from, to time.Time, limit int) ([]store.Alert, error) {
	r.reads.nearbyOf, r.reads.nearbyFrom, r.reads.nearbyTo, r.reads.nearbyLimit = a, from, to, limit
	return r.nearby, r.err
}

func (r *readerFake) StartedByCluster(_ context.Context, cluster string, from, to time.Time) (map[string]int, error) {
	r.reads.startedCluster, r.reads.startedFrom, r.reads.startedTo = cluster, from, to
	return r.startedByCluster, r.err
}

func (r *readerFake) Earlier(_ context.Context, a store.Alert, limit int) ([]store.Alert, error) {
	r.reads.earlierOf, r.reads.earlierLimit = a, limit
	return r.earlier, r.err
}

func (r *readerFake) EarlierStats(_ context.Context, a store.Alert) (store.EarlierStats, error) {
	r.reads.statsOf = a
	return r.earlierStats, r.err
}

func (r *readerFake) StartsOf(_ context.Context, cluster, alertname string, from, to time.Time) ([]time.Time, error) {
	r.reads.startsCluster, r.reads.startsName, r.reads.startsFrom, r.reads.startsTo = cluster, alertname, from, to
	return r.starts, r.err
}

var contextNow = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

func contextConfig() *config.Config {
	return &config.Config{Clusters: []config.Cluster{{Name: "prod-1", GrafanaURL: "https://grafana.example.com/d/x?ns={namespace}&from={from}&to={to}"}}}
}

func getContext(t *testing.T, r *readerFake, target string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux, contextConfig(), r, api.Deps{Now: func() time.Time { return contextNow }})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
	return w
}

func decodeContext(t *testing.T, w *httptest.ResponseRecorder) screens.Context {
	t.Helper()
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("GET context = %d, content-type %q, want 200 application/json; body %s", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
	var c screens.Context
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func grafanaLink(from, to time.Time) string {
	return "https://grafana.example.com/d/x?ns=shop&from=" + strconv.FormatInt(from.UnixMilli(), 10) + "&to=" + strconv.FormatInt(to.UnixMilli(), 10)
}

func ruleFor(t *testing.T, d time.Duration) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(series.AlertRule{Name: "HighErrorRate", For: d})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestContextHandler(t *testing.T) {
	starts := contextNow.Add(-time.Hour)
	alert := store.Alert{
		Cluster: "prod-1", Alertname: "HighErrorRate", App: "api", Status: store.StatusFiring, StartsAt: starts,
		Labels: map[string]string{"namespace": "shop"}, Annotations: map[string]string{"runbook_url": "https://wiki.example.com/r"},
		GeneratorURL: "javascript:alert(1)",
	}
	near := store.Alert{ID: 3, Cluster: "prod-1", Alertname: "PodCrashLooping", StartsAt: starts.Add(-10 * time.Minute), Status: store.StatusResolved}
	r := &readerFake{
		alert: alert, metrics: store.AlertMetrics{Status: store.MetricsOK, Rule: ruleFor(t, 5*time.Minute)},
		nearby:           []store.Alert{near, {ID: 7, Cluster: "prod-1", StartsAt: starts}},
		startedByCluster: map[string]int{"prod-1": 4, "prod-2": 2, "prod-3": 5},
		earlier:          []store.Alert{{ID: 2, Alertname: "HighErrorRate", Status: store.StatusResolved, StartsAt: starts.Add(-24 * time.Hour), EndsAt: starts.Add(-24*time.Hour + 4*time.Minute), ResolvedBy: "am"}},
		earlierStats:     store.EarlierStats{Count: 1200, MedianSeconds: 240, SelfResolved: 900},
		starts:           []time.Time{starts, starts.Add(-24 * time.Hour), starts.Add(-48 * time.Hour), starts.Add(-72 * time.Hour)},
	}

	got := decodeContext(t, getContext(t, r, "/api/v1/alerts/7/context"))

	cond := starts.Add(-5 * time.Minute)
	want := screens.Context{
		ConditionStart: cond,
		Nearby:         screens.Briefs([]store.Alert{near}),
		NearbyFrom:     cond.Add(-15 * time.Minute),
		NearbyTo:       cond.Add(15 * time.Minute),
		StartedHere:    4,
		OtherClusters:  []screens.ClusterCount{{Cluster: "prod-3", Count: 5}, {Cluster: "prod-2", Count: 2}},
		DailyAt:        starts,
		Earlier: screens.Earlier{
			Count: 1200, MedianSeconds: 240, SelfResolved: 900, Last: screens.Briefs(r.earlier),
			StartedTo: starts.Add(-time.Microsecond),
		},
		Links: screens.Links{Runbook: "https://wiki.example.com/r", Grafana: grafanaLink(cond.Add(-30*time.Minute), contextNow.Add(15*time.Minute))},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("context mismatch (-want +got):\n%s", diff)
	}
	alert.ID = 7
	wantReads := contextReads{
		nearbyOf: alert, nearbyFrom: cond.Add(-15 * time.Minute), nearbyTo: cond.Add(15 * time.Minute), nearbyLimit: 51,
		startedCluster: "prod-1", startedFrom: cond.Add(-15 * time.Minute), startedTo: cond.Add(15 * time.Minute),
		earlierOf: alert, statsOf: alert, earlierLimit: 5,
		startsCluster: "prod-1", startsName: "HighErrorRate",
		startsFrom: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC), startsTo: time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC),
	}
	if diff := cmp.Diff(wantReads, r.reads, cmp.AllowUnexported(contextReads{})); diff != "" {
		t.Errorf("reads mismatch (-want +got):\n%s", diff)
	}
}

// An alert whose rule waits longer than the window starts after it: the
// window link counts what the store says started there, not the nearby list
// plus the alert itself.
func TestContextHandlerLongFor(t *testing.T) {
	starts := contextNow.Add(-time.Hour)
	r := &readerFake{
		alert:   store.Alert{Cluster: "prod-1", Status: store.StatusFiring, StartsAt: starts},
		metrics: store.AlertMetrics{Status: store.MetricsOK, Rule: ruleFor(t, 20*time.Minute)},
		nearby:  []store.Alert{{ID: 3, Cluster: "prod-1", StartsAt: starts.Add(-30 * time.Minute)}},
		// The window ends before the alert starts: prod-1 had nothing in it.
		startedByCluster: map[string]int{"prod-2": 1},
	}

	got := decodeContext(t, getContext(t, r, "/api/v1/alerts/7/context"))

	wantFrom, wantTo := starts.Add(-35*time.Minute), starts.Add(-5*time.Minute)
	if !got.NearbyFrom.Equal(wantFrom) || !got.NearbyTo.Equal(wantTo) {
		t.Errorf("nearby window = [%v, %v], want [%v, %v]", got.NearbyFrom, got.NearbyTo, wantFrom, wantTo)
	}
	if got.StartedHere != 0 {
		t.Errorf("started_here = %d, want 0 (the alert started after its window)", got.StartedHere)
	}
	if want := []screens.ClusterCount{{Cluster: "prod-2", Count: 1}}; !cmp.Equal(got.OtherClusters, want) {
		t.Errorf("other_clusters = %v, want %v", got.OtherClusters, want)
	}
}

func TestContextHandlerWithoutRule(t *testing.T) {
	starts := contextNow.Add(-time.Hour)
	ends := starts.Add(20 * time.Minute)
	r := &readerFake{
		alert:      store.Alert{Cluster: "prod-1", Status: store.StatusResolved, StartsAt: starts, EndsAt: ends, Labels: map[string]string{"namespace": "shop"}},
		metricsErr: store.ErrNotFound,
		// Later firings at the same time of day do not make it daily.
		starts: []time.Time{starts.Add(24 * time.Hour), starts.Add(48 * time.Hour), starts.Add(72 * time.Hour)},
	}

	w := getContext(t, r, "/api/v1/alerts/7/context")

	got := decodeContext(t, w)
	if !got.ConditionStart.Equal(starts) {
		t.Errorf("condition_start = %v, want starts_at %v", got.ConditionStart, starts)
	}
	if want := grafanaLink(starts.Add(-30*time.Minute), ends.Add(15*time.Minute)); got.Links.Grafana != want {
		t.Errorf("grafana = %q, want %q", got.Links.Grafana, want)
	}
	for _, key := range []string{`"nearby":[]`, `"last":[]`} {
		if !strings.Contains(w.Body.String(), key) {
			t.Errorf("body %s lacks %s", w.Body, key)
		}
	}
	if strings.Contains(w.Body.String(), "daily_at") {
		t.Errorf("body %s has daily_at, want it omitted when the alert does not repeat daily", w.Body)
	}
}

func TestContextHandlerErrors(t *testing.T) {
	tests := []struct {
		name   string
		r      *readerFake
		target string
		want   int
	}{
		{name: "unknown id", r: &readerFake{alertErr: store.ErrNotFound}, target: "/api/v1/alerts/7/context", want: http.StatusNotFound},
		{name: "bad id", r: &readerFake{}, target: "/api/v1/alerts/x/context", want: http.StatusBadRequest},
		{name: "metrics error", r: &readerFake{metricsErr: errors.New("pq: secret")}, target: "/api/v1/alerts/7/context", want: http.StatusInternalServerError},
		{name: "read error", r: &readerFake{metricsErr: store.ErrNotFound, err: errors.New("pq: secret")}, target: "/api/v1/alerts/7/context", want: http.StatusInternalServerError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := getContext(t, tc.r, tc.target)
			if w.Code != tc.want || strings.Contains(w.Body.String(), "secret") {
				t.Errorf("GET %s = %d %s, want %d without the DB text", tc.target, w.Code, w.Body, tc.want)
			}
		})
	}
}
