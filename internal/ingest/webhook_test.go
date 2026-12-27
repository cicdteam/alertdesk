// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

type batch struct {
	alerts []store.Alert
	opts   store.UpsertOptions
}

type alertWriterFake struct {
	mu         sync.Mutex
	batches    []batch
	webhooks   []string
	heartbeats [][]string // the clusters of each RecordHeartbeat call
	upsertErr  error
	onUpsert   func() // runs before an upsert, outside the lock
}

func (f *alertWriterFake) UpsertAlerts(_ context.Context, alerts []store.Alert, o store.UpsertOptions) ([]store.UpsertResult, error) {
	if f.onUpsert != nil {
		f.onUpsert()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.upsertErr != nil {
		return nil, f.upsertErr
	}
	f.batches = append(f.batches, batch{slices.Clone(alerts), o})
	return make([]store.UpsertResult, len(alerts)), nil
}

func (f *alertWriterFake) RecordWebhook(_ context.Context, source string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.webhooks = append(f.webhooks, source)
	return nil
}

func (f *alertWriterFake) RecordHeartbeat(_ context.Context, _ string, clusters []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heartbeats = append(f.heartbeats, slices.Clone(clusters))
	return nil
}

type env struct {
	cfg *config.Config
	w   *alertWriterFake
	m   *Metrics
	h   http.Handler
}

func newEnv(t *testing.T, mod func(*config.Config)) *env {
	t.Helper()
	cfg := testConfig()
	cfg.Sources = append(cfg.Sources, config.Source{
		Name: "open", Cluster: "open", Clusters: map[string]string{"open": "open"}, WebhookAuth: "none",
	})
	if mod != nil {
		mod(cfg)
	}
	e := &env{cfg: cfg, w: &alertWriterFake{}}
	e.m = NewMetrics(prometheus.NewRegistry(), cfg.Sources)
	mux := http.NewServeMux()
	mux.Handle("/api/v1/webhook/alertmanager/{source}", NewWebhookHandler(cfg, e.w, e.m))
	e.h = mux
	return e
}

type req struct {
	method, source, token, ctype, body string
}

func (e *env) do(r req) int {
	return e.serve(r).Code
}

func (e *env) serve(r req) *httptest.ResponseRecorder {
	if r.method == "" {
		r.method = http.MethodPost
	}
	if r.source == "" {
		r.source = "prod-1"
	}
	if r.ctype == "" {
		r.ctype = "application/json; charset=utf-8"
	}
	hr := httptest.NewRequest(r.method, "/api/v1/webhook/alertmanager/"+r.source, strings.NewReader(r.body))
	hr.Header.Set("Content-Type", r.ctype)
	if r.token != "" {
		hr.Header.Set("Authorization", "Bearer "+r.token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, hr)
	return rec
}

const (
	goodToken = "s3cret"
	oneAlert  = `{"alerts":[{"status":"firing","labels":{"alertname":"%s"},"startsAt":"2026-12-17T10:00:00Z","fingerprint":"%s"}]}`
)

func alertJSON(name, fp string) string {
	return fmt.Sprintf(oneAlert, name, fp)
}

func alertsBody(items ...string) string {
	var parts []string
	for _, it := range items {
		parts = append(parts, strings.TrimSuffix(strings.TrimPrefix(it, `{"alerts":[`), "]}"))
	}
	return `{"alerts":[` + strings.Join(parts, ",") + "]}"
}

func TestWebhookStoresAlerts(t *testing.T) {
	e := newEnv(t, nil)
	body, err := os.ReadFile("testdata/webhook_firing.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := e.do(req{token: goodToken, body: string(body)}); got != http.StatusOK {
		t.Fatalf("status = %d, want 200", got)
	}
	if len(e.w.batches) != 1 || len(e.w.batches[0].alerts) != 2 {
		t.Fatalf("batches = %+v, want one batch of two", e.w.batches)
	}
	b := e.w.batches[0]
	if b.opts.Origin != store.OriginWebhook {
		t.Errorf("Origin = %q, want webhook", b.opts.Origin)
	}
	for _, a := range b.alerts {
		if a.Source != "prod-1" {
			t.Errorf("Source = %q, want prod-1", a.Source)
		}
	}
	if a := b.alerts[0]; a.App != "web" || a.Severity != "critical" || a.StartsAt.UnixMilli() != time.Date(2026, 12, 17, 7, 0, 0, 123_000_000, time.UTC).UnixMilli() {
		t.Errorf("alert[0] = %+v", a)
	}
	if !slices.Equal(e.w.webhooks, []string{"prod-1"}) {
		t.Errorf("RecordWebhook calls = %v, want [prod-1]", e.w.webhooks)
	}
	if got := testutil.ToFloat64(e.m.received.WithLabelValues("prod-1", "webhook", "resolved")); got != 1 {
		t.Errorf("received resolved = %v, want 1", got)
	}
}

func TestWebhookSkipsInvalidAlerts(t *testing.T) {
	e := newEnv(t, nil)
	body := alertsBody(alertJSON("A", "0123456789abcdef"), alertJSON("B", "zz"))
	if got := e.do(req{token: goodToken, body: body}); got != http.StatusOK {
		t.Fatalf("status = %d, want 200", got)
	}
	if len(e.w.batches) != 1 || len(e.w.batches[0].alerts) != 1 {
		t.Fatalf("batches = %+v, want one alert", e.w.batches)
	}
	if got := testutil.ToFloat64(e.m.rejected.WithLabelValues("prod-1", "fingerprint")); got != 1 {
		t.Errorf("rejected{fingerprint} = %v, want 1", got)
	}
}

// An alert over the size limits is trimmed and stored; it used to be dropped,
// and a webhook of only such alerts answered 400.
func TestWebhookStoresOversizedAlerts(t *testing.T) {
	e := newEnv(t, nil)
	labels := map[string]string{"alertname": "HighCPU", "x": strings.Repeat("v", 5000)}
	for i := range 70 {
		labels[fmt.Sprintf("l%02d", i)] = "v"
	}
	body, err := json.Marshal(map[string]any{"alerts": []map[string]any{{
		"status": "firing", "labels": labels, "startsAt": "2026-12-17T10:00:00Z", "fingerprint": "0123456789abcdef",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.do(req{token: goodToken, body: string(body)}); got != http.StatusOK {
		t.Fatalf("status = %d, want 200", got)
	}
	if len(e.w.batches) != 1 || len(e.w.batches[0].alerts) != 1 {
		t.Fatalf("batches = %d, want one batch of one alert", len(e.w.batches))
	}
	got := e.w.batches[0].alerts[0].Labels
	if len(got) != 64 || got["alertname"] != "HighCPU" || got["alertdesk_labels_trimmed"] != "true" {
		t.Errorf("labels: %d entries, alertname %q, marker %q; want 64, HighCPU, true", len(got), got["alertname"], got["alertdesk_labels_trimmed"])
	}
	if v := testutil.ToFloat64(e.m.trimmed.WithLabelValues("prod-1", "labels")); v != 1 {
		t.Errorf("trimmed{labels} = %v, want 1", v)
	}
	if v := testutil.ToFloat64(e.m.trimmed.WithLabelValues("prod-1", "annotations")); v != 0 {
		t.Errorf("trimmed{annotations} = %v, want 0", v)
	}
}

func TestWebhookRejects(t *testing.T) {
	valid := alertJSON("A", "0123456789abcdef")
	big := `{"alerts":[],"pad":"` + strings.Repeat("a", 10<<20) + `"}`
	many := `{"alerts":[` + strings.Repeat("{},", maxAlerts) + "{}]}"
	tests := []struct {
		name string
		r    req
		want int
	}{
		{"unknown source", req{source: "nope", token: goodToken, body: valid}, 404},
		{"missing bearer", req{body: valid}, 401},
		{"wrong bearer", req{token: "wrong", body: valid}, 401},
		{"longer bearer", req{token: goodToken + "x", body: valid}, 401},
		{"text/plain", req{token: goodToken, ctype: "text/plain", body: valid}, 415},
		{"malformed json", req{token: goodToken, body: "{"}, 400},
		{"too large", req{token: goodToken, body: big}, 413},
		{"too many alerts", req{token: goodToken, body: many}, 413},
		{"alerts not a list", req{token: goodToken, body: `{"alerts":{}}`}, 400},
		{"all invalid", req{token: goodToken, body: alertJSON("A", "zz")}, 400},
		{"GET", req{method: http.MethodGet, token: goodToken}, 405},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, nil)
			if got := e.do(tt.r); got != tt.want {
				t.Errorf("status = %d, want %d", got, tt.want)
			}
			if len(e.w.batches) != 0 {
				t.Errorf("wrote %d batches, want none", len(e.w.batches))
			}
		})
	}
}

func TestWebhookWithoutAlerts(t *testing.T) {
	for _, body := range []string{`{}`, `{"alerts":null}`, `{"alerts":[]}`} {
		e := newEnv(t, nil)
		if got := e.do(req{token: goodToken, body: body}); got != http.StatusOK {
			t.Errorf("status of %s = %d, want 200", body, got)
		}
	}
}

// The bodies of one source in work at once are bounded, so one source cannot
// exhaust the memory; the others go on.
func TestWebhookBoundsBodiesInWork(t *testing.T) {
	e := newEnv(t, nil)
	started, release := make(chan struct{}, 10), make(chan struct{})
	e.w.onUpsert = func() {
		started <- struct{}{}
		select {
		case <-release:
		case <-time.After(5 * time.Second): // let in by mistake: fail, do not hang
		}
	}
	full := strings.TrimSuffix(alertJSON("A", "0123456789abcdef"), "}")
	full += `,"pad":"` + strings.Repeat("a", maxBodyBytes-len(full)-len(`,"pad":""}`)) + `"}`
	var wg sync.WaitGroup
	for range webhookBudget / maxBodyBytes {
		wg.Go(func() {
			if got := e.do(req{token: goodToken, body: full}); got != http.StatusOK {
				t.Errorf("status within the budget = %d, want 200", got)
			}
		})
		<-started
	}

	small := alertJSON("B", "1111111111111111")
	for _, length := range []int64{int64(len(small)), -1} { // -1: a chunked body
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		over := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/webhook/alertmanager/prod-1", strings.NewReader(small))
		over.ContentLength = length
		over.Header.Set("Content-Type", "application/json")
		over.Header.Set("Authorization", "Bearer "+goodToken)
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, over)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("status over the budget, length %d = %d, want 503, which Alertmanager retries", length, rec.Code)
		}
	}

	wg.Go(func() {
		if got := e.do(req{source: "open", body: alertJSON("C", "2222222222222222")}); got != http.StatusOK {
			t.Errorf("status of another source = %d, want 200", got)
		}
	})
	<-started
	close(release)
	wg.Wait()
	if got := e.do(req{token: goodToken, body: full}); got != http.StatusOK {
		t.Errorf("status after the others are done = %d, want 200", got)
	}
}

func TestWebhookIgnoresAndHeartbeat(t *testing.T) {
	wd := alertJSON("Watchdog", "1111111111111111")
	ii := alertJSON("InfoInhibitor", "2222222222222222")
	real := alertJSON("HighCPU", "3333333333333333")

	e := newEnv(t, nil)
	if got := e.do(req{token: goodToken, body: alertsBody(wd, ii, real)}); got != http.StatusOK {
		t.Fatalf("status = %d, want 200", got)
	}
	if len(e.w.batches) != 1 || len(e.w.batches[0].alerts) != 1 || e.w.batches[0].alerts[0].Alertname != "HighCPU" {
		t.Errorf("batches = %+v, want only HighCPU", e.w.batches)
	}
	if diff := cmp.Diff([][]string{{"prod-1"}}, e.w.heartbeats); diff != "" {
		t.Errorf("heartbeats mismatch (-want +got):\n%s", diff)
	}

	e = newEnv(t, nil)
	if got := e.do(req{token: goodToken, body: alertsBody(wd)}); got != http.StatusOK {
		t.Fatalf("status = %d, want 200", got)
	}
	if len(e.w.batches) != 0 || len(e.w.heartbeats) != 1 || len(e.w.webhooks) != 1 {
		t.Errorf("batches=%d heartbeats=%v webhooks=%v, want 0/1/1", len(e.w.batches), e.w.heartbeats, e.w.webhooks)
	}

	e = newEnv(t, func(c *config.Config) { c.HeartbeatAlertname = "-" })
	if got := e.do(req{token: goodToken, body: alertsBody(wd)}); got != http.StatusOK {
		t.Fatalf("status = %d, want 200", got)
	}
	if len(e.w.heartbeats) != 0 {
		t.Errorf("heartbeats = %v, want none", e.w.heartbeats)
	}
}

// TestWebhookHeartbeatPerCluster checks that a Watchdog beats for the cluster
// its cluster label resolves to, and an unknown value for the source's cluster.
func TestWebhookHeartbeatPerCluster(t *testing.T) {
	watchdog := func(fp, cluster, status string) string {
		return fmt.Sprintf(`{"alerts":[{"status":%q,"labels":{"alertname":"Watchdog","cluster":%q},"startsAt":"2026-12-17T10:00:00Z","fingerprint":%q}]}`, status, cluster, fp)
	}
	tests := []struct {
		name string
		body string
		want [][]string
	}{
		{name: "mapped", body: watchdog("1111111111111111", "a", "firing"), want: [][]string{{"prod-1"}}},
		{name: "unknown value", body: watchdog("1111111111111111", "zzz", "firing"), want: [][]string{{"central"}}},
		{
			name: "distinct clusters",
			body: alertsBody(watchdog("1111111111111111", "a", "firing"), watchdog("2222222222222222", "b", "firing"),
				watchdog("3333333333333333", "a", "firing")),
			want: [][]string{{"prod-1", "prod-2"}},
		},
		{name: "resolved", body: watchdog("1111111111111111", "a", "resolved")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, func(c *config.Config) {
				c.Sources = append(c.Sources, config.Source{
					Name: "central", Cluster: "central", Clusters: map[string]string{"a": "prod-1", "b": "prod-2"},
					ClusterLabels: []string{"cluster"}, WebhookAuth: "none",
				})
			})
			if got := e.do(req{source: "central", body: tc.body}); got != http.StatusOK {
				t.Fatalf("status = %d, want 200", got)
			}
			if diff := cmp.Diff(tc.want, e.w.heartbeats); diff != "" {
				t.Errorf("heartbeats mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestWebhookNoneAuth(t *testing.T) {
	e := newEnv(t, nil)
	if got := e.do(req{source: "open", body: alertJSON("A", "0123456789abcdef")}); got != http.StatusOK {
		t.Errorf("status = %d, want 200", got)
	}
	if len(e.w.batches) != 1 {
		t.Errorf("batches = %d, want 1", len(e.w.batches))
	}
}

func TestWebhookStoreError(t *testing.T) {
	e := newEnv(t, nil)
	e.w.upsertErr = errors.New("db down")
	if got := e.do(req{token: goodToken, body: alertJSON("A", "0123456789abcdef")}); got != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", got)
	}
}

// TestWebhookOffSourceIsNotFound checks that a source with webhook_auth: off
// answers like an unknown one, so a stray Alertmanager cannot write to it.
func TestWebhookOffSourceIsNotFound(t *testing.T) {
	e := newEnv(t, func(c *config.Config) {
		c.Sources = append(c.Sources, config.Source{
			Name: "polled", Cluster: "polled", Clusters: map[string]string{"polled": "polled"}, WebhookAuth: "off",
		})
	})
	body := alertJSON("A", "0123456789abcdef")
	off := e.serve(req{source: "polled", body: body})
	unknown := e.serve(req{source: "nope", body: body})
	if off.Code != unknown.Code || off.Body.String() != unknown.Body.String() {
		t.Errorf("off source: %d %q, want the unknown source reply %d %q", off.Code, off.Body, unknown.Code, unknown.Body)
	}
	if len(e.w.batches) != 0 || len(e.w.webhooks) != 0 || len(e.w.heartbeats) != 0 {
		t.Errorf("batches=%d webhooks=%v heartbeats=%v, want no writes", len(e.w.batches), e.w.webhooks, e.w.heartbeats)
	}
}
