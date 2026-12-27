// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

type readerFake struct {
	filter   store.Filter
	page     store.Page
	alertErr error
	statuses []store.SourceStatus
	err      error

	view        store.SnapshotView
	viewErr     error
	requeueErr  error
	clusterRows []store.ClusterStatus

	alert      store.Alert
	metrics    store.AlertMetrics
	metricsErr error
	rules      []store.Rule
	ruleSrcs   []store.RuleSource
	rulesFor   string

	counts         []store.FiringCount
	muted          []store.MutedCount
	fresh, chronic []store.Alert
	truncated      bool
	known          []string // DashboardAlerts arguments
	cutoff         time.Time

	resolved      map[string]int
	resolvedSince time.Time
	noisy         []store.NoisyRow
	noisySince    time.Time
	noisyLimit    int
	brokenRules   int

	nearby           []store.Alert
	startedByCluster map[string]int
	earlier          []store.Alert
	earlierStats     store.EarlierStats
	starts           []time.Time
	reads            contextReads

	firings                  []store.Alert // every row of the fingerprint, newest first
	firingsSource, firingsFP string
	firingsBefore            time.Time

	resources      store.AlertResources // ErrNotFound without Data
	resourcesErr   error
	savedResources []store.AlertResources
	saveCtxErr     error // of the context of the last save, as it began
	saveErr        error
	saveHangs      bool // until its context ends
}

func (r *readerFake) AlertResourcesOf(context.Context, int64) (store.AlertResources, error) {
	if r.resourcesErr == nil && r.resources.Data == nil {
		return store.AlertResources{}, store.ErrNotFound
	}
	return r.resources, r.resourcesErr
}

func (r *readerFake) SaveAlertResources(ctx context.Context, _ int64, res store.AlertResources) error {
	r.savedResources = append(r.savedResources, res)
	r.saveCtxErr = ctx.Err()
	if r.saveHangs {
		<-ctx.Done()
		return ctx.Err()
	}
	return r.saveErr
}

func (r *readerFake) AlertMetricsOf(context.Context, int64) (store.AlertMetrics, error) {
	return r.metrics, r.metricsErr
}

func (r *readerFake) Rules(_ context.Context, cluster string) ([]store.Rule, error) {
	r.rulesFor = cluster
	return r.rules, r.err
}

func (r *readerFake) RuleSources(context.Context) ([]store.RuleSource, error) {
	return r.ruleSrcs, r.err
}

func (r *readerFake) SnapshotOf(context.Context, int64) (store.SnapshotView, error) {
	return r.view, r.viewErr
}

func (r *readerFake) RequeueSnapshot(context.Context, int64) error { return r.requeueErr }

func (r *readerFake) ClusterStatuses(context.Context) ([]store.ClusterStatus, error) {
	return r.clusterRows, r.err
}

func (r *readerFake) Alerts(_ context.Context, f store.Filter) (store.Page, error) {
	r.filter = f
	page := r.page
	page.Items = slices.Clone(page.Items) // the feed drops them as it goes
	return page, r.err
}

func (r *readerFake) Alert(_ context.Context, id int64) (store.Alert, error) {
	a := r.alert
	a.ID = id
	return a, r.alertErr
}

func (r *readerFake) SourceStatuses(context.Context) ([]store.SourceStatus, error) {
	return r.statuses, r.err
}

func serve(t *testing.T, r *readerFake, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	return serveDeps(t, r, api.Deps{}, method, target)
}

func serveDeps(t *testing.T, r *readerFake, d api.Deps, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux, &config.Config{
		Sources: []config.Source{
			{Name: "prod-1", Cluster: "prod-1", Clusters: map[string]string{"prod-1": "prod-1", "prod-3": "prod-3"}},
			{Name: "prod-2", Cluster: "prod-2"},
		},
		Clusters:      []config.Cluster{{Name: "prod-1", Kubernetes: &config.Kubernetes{}}, {Name: "prod-2"}},
		SeverityLabel: "severity",
		SeverityOrder: []string{"critical", "warning", "info"},
	}, r, d)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, target, nil))
	return w
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestListAlerts(t *testing.T) {
	r := &readerFake{page: store.Page{Items: []store.Alert{{ID: 7}}, NextCursor: "n", SilencedHidden: 3}}
	w := serve(t, r, "GET", "/api/v1/alerts?source=prod-1&cluster=prod-1&status=firing&alertname=X&app=Y"+
		"&from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00.5Z&started_from=2026-01-01T01:00:00Z&started_to=2026-01-01T02:00:00Z&cursor=c&limit=10"+
		"&fingerprint=0123456789abcdef")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, content-type %q", w.Code, w.Header().Get("Content-Type"))
	}
	want := store.Filter{
		Source: "prod-1", Cluster: "prod-1", Alertname: "X", App: "Y", Fingerprint: "0123456789abcdef", Status: store.StatusFiring,
		From: mustTime(t, "2026-01-01T00:00:00Z"), To: mustTime(t, "2026-01-02T00:00:00.5Z"),
		StartedFrom: mustTime(t, "2026-01-01T01:00:00Z"), StartedTo: mustTime(t, "2026-01-01T02:00:00Z"),
		Cursor: "c", Limit: 10, KnownSeverities: []string{"critical", "warning", "info"}, HideSilenced: true,
	}
	if diff := cmp.Diff(want, r.filter); diff != "" {
		t.Errorf("filter mismatch (-want +got):\n%s", diff)
	}
	var got store.Page
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 || got.Items[0].ID != 7 || got.NextCursor != "n" || got.SilencedHidden != 3 {
		t.Errorf("body = %s", w.Body)
	}
}

// The feed offers to silence the deployment of an alert only when that would
// mute the alert: not the one its shared snapshot names for another workload.
func TestListAlertsDeployment(t *testing.T) {
	hint := json.RawMessage(`{"deployment":"api"}`)
	r := &readerFake{page: store.Page{Items: []store.Alert{
		{ID: 1, Hint: hint, Labels: map[string]string{"namespace": "shop", "pod": "api-7b54ff8f8d-tjdmh"}},
		{ID: 2, Hint: hint, Labels: map[string]string{"namespace": "shop", "pod": "api-0"}},
	}}}
	var got struct {
		Items []struct {
			Deployment string `json:"deployment"`
		} `json:"items"`
	}
	if err := json.Unmarshal(serve(t, r, "GET", "/api/v1/alerts").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || got.Items[0].Deployment != "api" || got.Items[1].Deployment != "" {
		t.Errorf("deployments = %+v, want api and none", got.Items)
	}
}

func TestListAlertsDefaultWindow(t *testing.T) {
	r := &readerFake{}
	before := time.Now()
	serve(t, r, "GET", "/api/v1/alerts")
	after := time.Now()
	if lo, hi := before.Add(-24*time.Hour), after.Add(-24*time.Hour); r.filter.From.Before(lo) || r.filter.From.After(hi) {
		t.Errorf("From = %v, want between %v and %v", r.filter.From, lo, hi)
	}
	// To stays open: a firing alert that starts ahead of the clock is listed.
	if !r.filter.To.IsZero() {
		t.Errorf("To = %v, want zero", r.filter.To)
	}
	// An explicit started window disables the default.
	serve(t, r, "GET", "/api/v1/alerts?started_from=2026-01-01T00:00:00Z")
	if !r.filter.From.IsZero() || !r.filter.To.IsZero() {
		t.Errorf("From/To = %v/%v, want zero", r.filter.From, r.filter.To)
	}
}

func TestListAlertsBadParams(t *testing.T) {
	for _, q := range []string{
		"status=bogus", "from=yesterday", "to=1", "started_from=x", "started_to=x",
		"from=2026-01-02T00:00:00Z&to=2026-01-01T00:00:00Z",
		"started_from=2026-01-02T00:00:00Z&started_to=2026-01-01T00:00:00Z",
		"limit=-1", "limit=abc",
		"fingerprint=XYZ", "fingerprint=0123456789ABCDEF",
		"silence=XYZ", "silence=", strings.Repeat("&silence="+silenceID, 3),
	} {
		if w := serve(t, &readerFake{}, "GET", "/api/v1/alerts?"+q); w.Code != 400 {
			t.Errorf("GET ?%s = %d, want 400", q, w.Code)
		}
	}
	w := serve(t, &readerFake{err: store.ErrBadCursor}, "GET", "/api/v1/alerts?cursor=x")
	if w.Code != 400 {
		t.Errorf("bad cursor = %d, want 400", w.Code)
	}
	w = serve(t, &readerFake{err: errors.New("pq: secret detail")}, "GET", "/api/v1/alerts")
	if w.Code != 500 || w.Body.String() != "{\"error\":\"internal error\"}\n" {
		t.Errorf("db error = %d %q, want 500 without detail", w.Code, w.Body)
	}
}

func TestParseFilterScreens(t *testing.T) {
	r := &readerFake{page: store.Page{Truncated: true}}
	w := serve(t, r, "GET", "/api/v1/alerts?severity=critical&severity=%3F&node=w1&label.namespace=shop&label.pod=api-1&q=x&inhibited=include")
	if w.Code != 200 {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
	want := store.Filter{
		Severities: []string{"critical", "?"}, KnownSeverities: []string{"critical", "warning", "info"},
		Node: "w1", Labels: map[string]string{"namespace": "shop", "pod": "api-1"}, Query: "x", IncludeInhibited: true,
		HideSilenced: true,
	}
	if diff := cmp.Diff(want, r.filter, cmpopts.IgnoreFields(store.Filter{}, "From", "To")); diff != "" {
		t.Errorf("filter mismatch (-want +got):\n%s", diff)
	}
	if !strings.Contains(w.Body.String(), `"truncated":true`) {
		t.Errorf("body = %s, want truncated true", w.Body)
	}

	for _, tc := range []struct {
		query string
		want  int
	}{
		{"label.=x", 400},
		{"label.1a=x", 400},
		{"label.a-b=x", 400},
		{"label.a=1&label.a=2", 400},
		{labelParams(64), 200},
		{labelParams(65), 400},
		{"q=" + strings.Repeat("x", 200), 200},
		{"q=" + strings.Repeat("x", 201), 400},
		{"inhibited=yes", 400},
	} {
		if w := serve(t, &readerFake{}, "GET", "/api/v1/alerts?"+tc.query); w.Code != tc.want {
			t.Errorf("GET ?%.40s = %d, want %d", tc.query, w.Code, tc.want)
		}
	}
}

func TestListAlertsSilenced(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  bool
	}{
		{"", true},
		{"?silenced=include", false},
	} {
		r := &readerFake{}
		if w := serve(t, r, "GET", "/api/v1/alerts"+tc.query); w.Code != 200 {
			t.Errorf("GET %q = %d, want 200", tc.query, w.Code)
			continue
		}
		if r.filter.HideSilenced != tc.want {
			t.Errorf("GET %q: HideSilenced = %v, want %v", tc.query, r.filter.HideSilenced, tc.want)
		}
	}
	w := serve(t, &readerFake{}, "GET", "/api/v1/alerts?silenced=yes")
	if want := "{\"error\":\"invalid silenced, want include\"}\n"; w.Code != 400 || w.Body.String() != want {
		t.Errorf("GET ?silenced=yes = %d %q, want 400 %q", w.Code, w.Body, want)
	}
}

// labelParams returns n label.<name>=v parameters, each led by &.
func labelParams(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "&label.l%d=v", i)
	}
	return b.String()
}

func TestGetAlert(t *testing.T) {
	if w := serve(t, &readerFake{}, "GET", "/api/v1/alerts/5"); w.Code != 200 {
		t.Errorf("GET 5 = %d, want 200", w.Code)
	}
	if w := serve(t, &readerFake{alertErr: store.ErrNotFound}, "GET", "/api/v1/alerts/5"); w.Code != 404 {
		t.Errorf("not found = %d, want 404", w.Code)
	}
	if w := serve(t, &readerFake{}, "GET", "/api/v1/alerts/abc"); w.Code != 400 {
		t.Errorf("abc = %d, want 400", w.Code)
	}
	if w := serve(t, &readerFake{}, "POST", "/api/v1/alerts/5"); w.Code != 405 {
		t.Errorf("POST = %d, want 405", w.Code)
	}
}

func TestListSources(t *testing.T) {
	ts := mustTime(t, "2026-01-01T00:00:00Z")
	r := &readerFake{statuses: []store.SourceStatus{
		{Source: "prod-1", LastWebhookAt: ts, Heartbeats: map[string]time.Time{"prod-1": ts}}, {Source: "removed", LastWebhookAt: ts},
	}}
	w := serve(t, r, "GET", "/api/v1/sources")
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	var got []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0]["source"] != "prod-1" || got[1]["source"] != "prod-2" {
		t.Fatalf("body = %s", w.Body)
	}
	if got[0]["last_webhook_at"] != "2026-01-01T00:00:00Z" {
		t.Errorf("prod-1 = %v", got[0])
	}
	if diff := cmp.Diff(map[string]any{"prod-1": "2026-01-01T00:00:00Z"}, got[0]["heartbeats"]); diff != "" {
		t.Errorf("prod-1 heartbeats mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]any{"prod-1", "prod-3"}, got[0]["clusters"]); diff != "" {
		t.Errorf("prod-1 clusters mismatch (-want +got):\n%s", diff)
	}
	if _, ok := got[1]["last_webhook_at"]; ok {
		t.Errorf("prod-2 has times: %v", got[1])
	}
	if _, ok := got[1]["heartbeats"]; ok {
		t.Errorf("prod-2 has heartbeats: %v", got[1])
	}
}

// A source is stale by the rule that gives its clusters no data on the dashboard.
func TestListSourcesStale(t *testing.T) {
	now := mustTime(t, "2026-01-01T00:00:00Z")
	mux := http.NewServeMux()
	api.Register(mux, &config.Config{
		PollInterval: time.Minute,
		Sources:      []config.Source{{Name: "heard", Cluster: "a"}, {Name: "lost", Cluster: "b"}, {Name: "never", Cluster: "c"}},
	}, &readerFake{statuses: []store.SourceStatus{
		{Source: "heard", LastPollOKAt: now.Add(-3 * time.Minute), LastPollErrorAt: now},
		{Source: "lost", LastPollOKAt: now.Add(-3*time.Minute - time.Second)},
	}}, api.Deps{Now: func() time.Time { return now }})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/sources", nil))
	var got []struct {
		Source string `json:"source"`
		Stale  bool   `json:"stale"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	stale := map[string]bool{}
	for _, s := range got {
		stale[s.Source] = s.Stale
	}
	if diff := cmp.Diff(map[string]bool{"heard": false, "lost": true, "never": true}, stale); diff != "" {
		t.Errorf("stale mismatch (-want +got):\n%s", diff)
	}
}

func TestGetSnapshot(t *testing.T) {
	decode := func(w *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatalf("body %q: %v", w.Body, err)
		}
		return m
	}

	w := serve(t, &readerFake{view: store.SnapshotView{Status: store.SnapshotPending, QueuePosition: 3}}, "GET", "/api/v1/alerts/5/snapshot")
	m := decode(w)
	if w.Code != 200 || m["status"] != "pending" || m["queue_position"] != float64(3) {
		t.Errorf("pending = %d %s", w.Code, w.Body)
	}
	if _, ok := m["snapshot"]; ok {
		t.Errorf("pending body has snapshot: %s", w.Body)
	}

	rec := &store.SnapshotRecord{
		ID: 9, Status: "ok", TakenAt: mustTime(t, "2026-01-01T00:00:00Z"), Data: json.RawMessage(`{"version":1}`),
	}
	w = serve(t, &readerFake{view: store.SnapshotView{Status: "ok", Snapshot: rec}}, "GET", "/api/v1/alerts/5/snapshot")
	m = decode(w)
	snap, _ := m["snapshot"].(map[string]any)
	data, _ := snap["data"].(map[string]any)
	if w.Code != 200 || data["version"] != float64(1) || snap["id"] != float64(9) || snap["taken_at"] != "2026-01-01T00:00:00Z" {
		t.Errorf("completed = %d %s", w.Code, w.Body)
	}

	if w := serve(t, &readerFake{viewErr: store.ErrNotFound}, "GET", "/api/v1/alerts/5/snapshot"); w.Code != 404 {
		t.Errorf("unknown = %d, want 404", w.Code)
	}
	if w := serve(t, &readerFake{viewErr: errors.New("pq: secret")}, "GET", "/api/v1/alerts/5/snapshot"); w.Code != 500 || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("db error = %d %s", w.Code, w.Body)
	}
	if w := serve(t, &readerFake{}, "GET", "/api/v1/alerts/x/snapshot"); w.Code != 400 {
		t.Errorf("bad id = %d, want 400", w.Code)
	}
}

func TestRequeueSnapshot(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{{nil, 202}, {store.ErrConflict, 409}, {store.ErrNotFound, 404}, {errors.New("boom"), 500}} {
		if w := serve(t, &readerFake{requeueErr: c.err}, "POST", "/api/v1/alerts/5/snapshot"); w.Code != c.want {
			t.Errorf("POST with %v = %d, want %d", c.err, w.Code, c.want)
		}
	}
}

func TestListClusters(t *testing.T) {
	ts := mustTime(t, "2026-01-01T00:00:00Z")
	r := &readerFake{clusterRows: []store.ClusterStatus{
		{Cluster: "prod-1", Failures: 2, LastErrorAt: &ts, LastError: "timeout"},
		{Cluster: "removed", Failures: 1},
	}}
	w := serve(t, r, "GET", "/api/v1/clusters")
	var got []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q: %v", w.Body, err)
	}
	if len(got) != 2 || got[0]["name"] != "prod-1" || got[1]["name"] != "prod-2" {
		t.Fatalf("body = %s", w.Body)
	}
	if got[0]["kubernetes"] != true || got[0]["failures"] != float64(2) || got[0]["last_error"] != "timeout" || got[0]["last_error_at"] != "2026-01-01T00:00:00Z" {
		t.Errorf("prod-1 = %v", got[0])
	}
	if got[1]["kubernetes"] != false || got[1]["failures"] != float64(0) {
		t.Errorf("prod-2 = %v", got[1])
	}
	if _, ok := got[1]["open_until"]; ok {
		t.Errorf("prod-2 has open_until: %v", got[1])
	}
}

func TestGetSettings(t *testing.T) {
	order := []string{"critical", "warning", "info"}
	tests := []struct {
		name      string
		ignore    []string
		heartbeat string
		want      string
	}{
		{
			name:      "heartbeat already ignored",
			ignore:    []string{"Watchdog", "InfoInhibitor"},
			heartbeat: "Watchdog",
			want:      `{"app_labels":["app","deployment"],"max_silence":"36h","reporter_containers":["exporter","monitoring/agent"],"severity_order":["critical","warning","info"],"unstored_alertnames":["Watchdog","InfoInhibitor"],"version":"1.2.3"}`,
		},
		{
			name:      "heartbeat not ignored",
			ignore:    []string{"InfoInhibitor"},
			heartbeat: "DeadMansSwitch",
			want:      `{"app_labels":["app","deployment"],"max_silence":"36h","reporter_containers":["exporter","monitoring/agent"],"severity_order":["critical","warning","info"],"unstored_alertnames":["InfoInhibitor","DeadMansSwitch"],"version":"1.2.3"}`,
		},
		{
			name:      "heartbeat off, nothing ignored",
			heartbeat: "-",
			want:      `{"app_labels":["app","deployment"],"max_silence":"36h","reporter_containers":["exporter","monitoring/agent"],"severity_order":["critical","warning","info"],"unstored_alertnames":[],"version":"1.2.3"}`,
		},
		{
			name: "heartbeat empty, nothing ignored",
			want: `{"app_labels":["app","deployment"],"max_silence":"36h","reporter_containers":["exporter","monitoring/agent"],"severity_order":["critical","warning","info"],"unstored_alertnames":[],"version":"1.2.3"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api.Register(mux, &config.Config{
				AppLabels:          []string{"app", "deployment"},
				SeverityOrder:      order,
				IgnoreAlertnames:   tt.ignore,
				HeartbeatAlertname: tt.heartbeat,
				Snapshot:           config.Snapshot{ReporterContainers: []string{"exporter", "monitoring/agent"}},
			}, &readerFake{}, api.Deps{MaxSilence: 36 * time.Hour, Version: "1.2.3"})
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/settings", nil))
			if want := tt.want + "\n"; w.Code != 200 || w.Body.String() != want {
				t.Errorf("GET /api/v1/settings = %d %q, want 200 %q", w.Code, w.Body, want)
			}
		})
	}
}

// A source tells the clusters whose heartbeat stopped, by the rule of NO
// HEARTBEAT on the dashboard, but only those that had one.
func TestListSourcesSilent(t *testing.T) {
	now := mustTime(t, "2026-01-01T00:00:00Z")
	fresh, old := now.Add(-time.Minute), now.Add(-10*time.Minute)
	// fallback is the cluster of alerts without a known label: no heartbeat is due from it.
	src := config.Source{Name: "central", Cluster: "fallback", Clusters: map[string]string{
		"a": "beats", "b": "stopped", "b2": "stopped", "c": "also", "d": "never",
	}}
	beats := map[string]time.Time{"beats": fresh, "stopped": old, "also": old, "fallback": old, "removed": old}
	tests := []struct {
		name      string
		heartbeat string
		pollOK    time.Time
		want      []string
	}{
		{name: "polled", heartbeat: "Watchdog", pollOK: fresh, want: []string{"also", "stopped"}},
		{name: "not polled", heartbeat: "Watchdog", pollOK: old},
		{name: "heartbeat off", heartbeat: "-", pollOK: fresh},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api.Register(mux, &config.Config{PollInterval: time.Minute, HeartbeatAlertname: tc.heartbeat, Sources: []config.Source{src}},
				&readerFake{statuses: []store.SourceStatus{{Source: "central", LastPollOKAt: tc.pollOK, Heartbeats: beats}}},
				api.Deps{Now: func() time.Time { return now }})
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/sources", nil))
			var got []struct {
				Silent []string `json:"silent"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 {
				t.Fatalf("body = %s, want one source", w.Body)
			}
			if diff := cmp.Diff(tc.want, got[0].Silent); diff != "" {
				t.Errorf("silent mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
