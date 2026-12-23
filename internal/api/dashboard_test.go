// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/auth"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/screens"
	"github.com/cicdteam/alertdesk/internal/store"
)

func (r *readerFake) FiringCounts(context.Context) ([]store.FiringCount, error) {
	return r.counts, r.err
}

func (r *readerFake) MutedCounts(context.Context) ([]store.MutedCount, error) {
	return r.muted, r.err
}

func (r *readerFake) DashboardAlerts(_ context.Context, known []string, cutoff time.Time) (fresh, chronic []store.Alert, truncated bool, err error) {
	r.known, r.cutoff = known, cutoff
	return r.fresh, r.chronic, r.truncated, r.err
}

func (r *readerFake) ResolvedCounts(_ context.Context, since time.Time) (map[string]int, error) {
	r.resolvedSince = since
	return r.resolved, r.err
}

func (r *readerFake) Noisy(_ context.Context, since time.Time, limit int) ([]store.NoisyRow, error) {
	r.noisySince, r.noisyLimit = since, limit
	return r.noisy, r.err
}

func (r *readerFake) BrokenRuleCount(context.Context) (int, error) {
	return r.brokenRules, r.err
}

func getDashboard(t *testing.T, cfg *config.Config, r *readerFake, now time.Time) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	api.Register(mux, cfg, r, api.Deps{Now: func() time.Time { return now }})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/dashboard", nil))
	return w
}

func TestDashboardHandler(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	cfg := &config.Config{
		PollInterval: time.Minute, HeartbeatAlertname: "Watchdog",
		SeverityOrder: []string{"critical", "warning", "info"},
		Sources:       []config.Source{{Name: "prod-1", Cluster: "prod-1"}, {Name: "prod-2", Cluster: "prod-2"}},
	}
	firing := []store.Alert{{
		ID: 7, Cluster: "prod-1", App: "api", Alertname: "HighErrorRate", Severity: "critical",
		Status: store.StatusFiring, State: "active", StartsAt: now.Add(-time.Hour),
	}}
	chronic := []store.Alert{{
		ID: 8, Cluster: "prod-1", Alertname: "DiskFull", Severity: "warning",
		Status: store.StatusFiring, State: "active", StartsAt: now.Add(-30 * time.Hour),
	}}
	counts := []store.FiringCount{{Cluster: "prod-1", Severity: "critical", N: 9}, {Cluster: "prod-1", Severity: "warning", Silenced: true, N: 2}}
	statuses := []store.SourceStatus{{Source: "prod-1", LastPollOKAt: now.Add(-time.Minute), Heartbeats: map[string]time.Time{"prod-1": now.Add(-time.Minute)}}}
	r := &readerFake{
		counts: counts, fresh: firing, chronic: chronic, truncated: true, statuses: statuses,
		resolved: map[string]int{"critical": 2, "": 1}, noisy: []store.NoisyRow{{Cluster: "prod-1", App: "api", Count: 3}},
		brokenRules: 4, ruleSrcs: []store.RuleSource{{Cluster: "prod-2", LastErrorAt: now.Add(-time.Minute), LastError: "connection refused"}},
	}

	w := getDashboard(t, cfg, r, now)

	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("GET /api/v1/dashboard = %d, content-type %q, want 200 application/json; body %s", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
	built := screens.Build(screens.Input{
		Now: now, Config: cfg, Counts: counts, Firing: firing, Chronic: chronic, Sources: statuses, Resolved: r.resolved, Noisy: r.noisy,
		BrokenRules: r.brokenRules, RuleSources: r.ruleSrcs,
	})
	built.Truncated = true
	wantJSON, err := json.Marshal(built)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wantJSON, &want); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("body mismatch (-want +got):\n%s", diff)
	}
	if tile := `"state":"firing","counts":{"critical":9},"silenced":2`; !strings.Contains(w.Body.String(), tile) {
		t.Errorf("body %s lacks %s", w.Body, tile)
	}
	if noisy := `"noisy_24h":[{"cluster":"prod-1","app":"api","alertname":"","count":3}]`; !strings.Contains(w.Body.String(), noisy) {
		t.Errorf("body %s lacks %s", w.Body, noisy)
	}
	if broken := `"broken_rules":4,"broken_rule_sources":[{"cluster":"prod-2","origin":0,"last_error_at":"2026-12-18T11:59:00Z","last_error":"connection refused"}]`; !strings.Contains(w.Body.String(), broken) {
		t.Errorf("body %s lacks %s", w.Body, broken)
	}
	if want := now.Add(-24 * time.Hour); !slices.Equal(r.known, cfg.SeverityOrder) || !r.cutoff.Equal(want) {
		t.Errorf("DashboardAlerts(known, cutoff) = (%q, %v), want (%q, %v)", r.known, r.cutoff, cfg.SeverityOrder, want)
	}
	if want := now.Add(-12 * time.Hour); !r.resolvedSince.Equal(want) {
		t.Errorf("ResolvedCounts since = %v, want %v", r.resolvedSince, want)
	}
	if want := now.Add(-24 * time.Hour); !r.noisySince.Equal(want) || r.noisyLimit != 5 {
		t.Errorf("Noisy(since, limit) = (%v, %d), want (%v, 5)", r.noisySince, r.noisyLimit, want)
	}
}

func TestDashboardHandlerError(t *testing.T) {
	cfg := &config.Config{PollInterval: time.Minute, Sources: []config.Source{{Name: "prod-1", Cluster: "prod-1"}}}
	w := getDashboard(t, cfg, &readerFake{err: errors.New("pq: secret detail")}, time.Now())
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "internal error") || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("GET /api/v1/dashboard with a reader error = %d %s, want 500 internal error", w.Code, w.Body)
	}
}

// TestClusterRefresh checks that a refresh polls at once, in parallel, every
// source that maps to the cluster and no other, and answers once they are
// done. The user has no right to silence: a refresh changes nothing in
// Alertmanager.
func TestClusterRefresh(t *testing.T) {
	cfg := &config.Config{Sources: []config.Source{
		{Name: "a", Cluster: "prod-1"},
		{Name: "b", Cluster: "b", Clusters: map[string]string{"p1": "prod-1", "p2": "prod-2"}},
		{Name: "c", Cluster: "prod-2"},
	}}
	viewer := auth.WithUser(context.Background(), auth.User{Login: "viewer"})
	tests := []struct {
		name, method, target string
		wantCode             int
		want                 []string
	}{
		{name: "cluster", method: "POST", target: "/api/v1/clusters/prod-1/refresh", wantCode: 204, want: []string{"a", "b"}},
		{name: "unknown cluster", method: "POST", target: "/api/v1/clusters/prod-9/refresh", wantCode: 404},
		{name: "GET", method: "GET", target: "/api/v1/clusters/prod-1/refresh", wantCode: 405},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				mu   sync.Mutex
				got  []string
				both sync.WaitGroup // each call waits for the others: polled one by one, the first never returns
			)
			both.Add(len(tt.want))
			d := api.Deps{
				Repoll: func(_ context.Context, source string) {
					mu.Lock()
					got = append(got, source)
					mu.Unlock()
					both.Done()
					both.Wait()
				},
				RepollWait: 5 * time.Second,
			}
			mux := http.NewServeMux()
			api.Register(mux, cfg, &readerFake{}, d)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequestWithContext(viewer, tt.method, tt.target, nil))
			if w.Code != tt.wantCode {
				t.Errorf("%s %s = %d, want %d", tt.method, tt.target, w.Code, tt.wantCode)
			}
			mu.Lock()
			defer mu.Unlock()
			slices.Sort(got)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("repolled sources (-want +got):\n%s", diff)
			}
		})
	}
}
