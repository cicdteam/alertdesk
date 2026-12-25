// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/ingest"
	"github.com/cicdteam/alertdesk/internal/store"
)

type pingerStub struct {
	err   error
	block bool
}

func (p pingerStub) Ping(ctx context.Context) error {
	if p.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return p.err
}

type storeFake struct{}

func (storeFake) UpsertAlerts(context.Context, []store.Alert, store.UpsertOptions) ([]store.UpsertResult, error) {
	return nil, nil
}
func (storeFake) RecordWebhook(context.Context, string) error             { return nil }
func (storeFake) RecordHeartbeat(context.Context, string, []string) error { return nil }
func (storeFake) Alerts(context.Context, store.Filter) (store.Page, error) {
	return store.Page{}, nil
}
func (storeFake) Alert(context.Context, int64) (store.Alert, error) { return store.Alert{}, nil }
func (storeFake) SourceStatuses(context.Context) ([]store.SourceStatus, error) {
	return nil, nil
}

func (storeFake) FiringCounts(context.Context) ([]store.FiringCount, error) { return nil, nil }
func (storeFake) MutedCounts(context.Context) ([]store.MutedCount, error)   { return nil, nil }
func (storeFake) DashboardAlerts(context.Context, []string, time.Time) (fresh, chronic []store.Alert, truncated bool, err error) {
	return nil, nil, false, nil
}

func (storeFake) SnapshotOf(context.Context, int64) (store.SnapshotView, error) {
	return store.SnapshotView{}, nil
}
func (storeFake) RequeueSnapshot(context.Context, int64) error { return nil }
func (storeFake) ClusterStatuses(context.Context) ([]store.ClusterStatus, error) {
	return nil, nil
}

func newHandlers(t *testing.T, db Pinger, auth func(http.Handler) http.Handler) (main, metrics http.Handler) {
	t.Helper()
	return New(testOptions(t, db, auth))
}

// testOptions returns the Options of newHandlers; a nil auth lets every request through.
func testOptions(t *testing.T, db Pinger, auth func(http.Handler) http.Handler) Options {
	t.Helper()
	cfg := &config.Config{Sources: []config.Source{{
		Name: "prod-1", Cluster: "prod-1", Clusters: map[string]string{"prod-1": "prod-1"}, WebhookToken: "s3cret",
	}}}
	reg := prometheus.NewRegistry()
	if auth == nil {
		auth = func(h http.Handler) http.Handler { return h }
	}
	return Options{
		Config: cfg, DB: db, Writer: storeFake{}, Reader: storeFake{},
		Registry: reg, Metrics: ingest.NewMetrics(reg, cfg.Sources), Auth: auth,
	}
}

const indexHTML = "<!doctype html><title>alertdesk</title>"

// newUIHandler returns the main handler with a built UI mounted.
func newUIHandler(t *testing.T, auth func(http.Handler) http.Handler) http.Handler {
	t.Helper()
	o := testOptions(t, pingerStub{}, auth)
	o.UI = fstest.MapFS{"index.html": {Data: []byte(indexHTML)}}
	m, _ := New(o)
	return m
}

func do(h http.Handler, method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(`{"alerts":[]}`))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

const webhookPath = "/api/v1/webhook/alertmanager/prod-1"

func TestHealthz(t *testing.T) {
	m, _ := newHandlers(t, pingerStub{err: errors.New("down")}, nil)
	if got := do(m, "GET", "/healthz", nil).Code; got != 200 {
		t.Errorf("GET /healthz = %d, want 200", got)
	}
}

func TestReadyz(t *testing.T) {
	tests := []struct {
		name     string
		db       pingerStub
		wantCode int
		wantBody string
	}{
		{"ok", pingerStub{}, 200, ""},
		{"error", pingerStub{err: errors.New("secret detail")}, 503, "not ready"},
		{"blocked", pingerStub{block: true}, 503, "not ready"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newHandlers(t, tc.db, nil)
			start := time.Now()
			w := do(m, "GET", "/readyz", nil)
			if w.Code != tc.wantCode {
				t.Errorf("GET /readyz = %d, want %d", w.Code, tc.wantCode)
			}
			if tc.wantBody != "" && w.Body.String() != tc.wantBody {
				t.Errorf("body = %q, want %q", w.Body.String(), tc.wantBody)
			}
			if d := time.Since(start); d > 3*time.Second {
				t.Errorf("took %v, want within the 2s deadline", d)
			}
		})
	}
}

func TestMetricsOnlyOnMetricsHandler(t *testing.T) {
	m, mh := newHandlers(t, pingerStub{}, nil)
	w := do(mh, "GET", "/metrics", nil)
	want := `alertdesk_alerts_received_total{origin="webhook",source="prod-1",status="firing"} 0`
	if !strings.Contains(w.Body.String(), want) {
		t.Errorf("metrics lack %q", want)
	}
	if got := do(m, "GET", "/metrics", nil).Code; got != 404 {
		t.Errorf("GET /metrics on main = %d, want 404", got)
	}
}

func TestWebhookMounted(t *testing.T) {
	m, _ := newHandlers(t, pingerStub{}, nil)
	if got := do(m, "POST", webhookPath, nil).Code; got != 401 {
		t.Errorf("POST webhook without token = %d, want 401", got)
	}
}

func TestAuthWrapsAPI(t *testing.T) {
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
	}
	m, _ := newHandlers(t, pingerStub{}, deny)
	for _, p := range []string{"/api/v1/alerts", "/api/v1/sources", "/api/v1/settings"} {
		if got := do(m, "GET", p, nil).Code; got != 401 {
			t.Errorf("GET %s = %d, want 401", p, got)
		}
	}
	h := map[string]string{"Authorization": "Bearer s3cret"}
	if got := do(m, "POST", webhookPath, h).Code; got == 401 {
		t.Errorf("webhook with token = 401, want it unaffected by Auth")
	}
	if got := do(m, "GET", "/healthz", nil).Code; got != 200 {
		t.Errorf("GET /healthz = %d, want 200", got)
	}
}

// TestClusterRefreshNeedsSession checks that the refresh of a cluster is
// mounted behind Auth like the read routes.
func TestClusterRefreshNeedsSession(t *testing.T) {
	const p = "/api/v1/clusters/prod-1/refresh"
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
	}
	m, _ := newHandlers(t, pingerStub{}, deny)
	if got := do(m, "POST", p, nil).Code; got != 401 {
		t.Errorf("POST %s without a session = %d, want 401", p, got)
	}
	m, _ = newHandlers(t, pingerStub{}, nil)
	if got := do(m, "POST", p, nil).Code; got != 204 {
		t.Errorf("POST %s with a session = %d, want 204", p, got)
	}
}

func TestAuthRoutesBypassMiddleware(t *testing.T) {
	cfg := &config.Config{Sources: []config.Source{{
		Name: "prod-1", Cluster: "prod-1", Clusters: map[string]string{"prod-1": "prod-1"}, WebhookToken: "s3cret",
	}}}
	reg := prometheus.NewRegistry()
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
	}
	m, _ := New(Options{
		Config: cfg, DB: pingerStub{}, Writer: storeFake{}, Reader: storeFake{},
		Registry: reg, Metrics: ingest.NewMetrics(reg, cfg.Sources), Auth: deny,
		AuthRoutes: func(mux *http.ServeMux) {
			mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
		},
	})
	if got := do(m, "POST", "/api/v1/auth/login", nil).Code; got != 200 {
		t.Errorf("POST login without session = %d, want 200", got)
	}
	if got := do(m, "GET", "/api/v1/alerts", nil).Code; got != 401 {
		t.Errorf("GET /api/v1/alerts = %d, want 401", got)
	}
	if got := do(m, "POST", webhookPath, map[string]string{"Authorization": "Bearer s3cret"}).Code; got == 401 {
		t.Errorf("webhook with token = 401, want it unaffected")
	}
}

func TestCrossOriginBlocked(t *testing.T) {
	m, _ := newHandlers(t, pingerStub{}, nil)
	h := map[string]string{"Authorization": "Bearer s3cret"}
	if got := do(m, "POST", webhookPath, map[string]string{"Authorization": "Bearer s3cret", "Sec-Fetch-Site": "cross-site"}).Code; got != 403 {
		t.Errorf("cross-site POST = %d, want 403", got)
	}
	if got := do(m, "POST", webhookPath, h).Code; got == 403 {
		t.Errorf("POST without Sec-Fetch-Site = 403, want allowed")
	}
}

func TestCrossOriginSnapshotRequeueBlocked(t *testing.T) {
	m, _ := newHandlers(t, pingerStub{}, nil)
	const target = "http://alertdesk.example.com/api/v1/alerts/5/snapshot"
	if got := do(m, "POST", target, map[string]string{"Origin": "https://evil.example.com"}).Code; got != 403 {
		t.Errorf("cross-origin POST %s = %d, want 403", target, got)
	}
	if got := do(m, "POST", target, map[string]string{"Origin": "http://alertdesk.example.com"}).Code; got != 202 {
		t.Errorf("same-origin POST %s = %d, want 202", target, got)
	}
}

func TestSecurityHeaders(t *testing.T) {
	const wantCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
		"object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
	}
	open, denied := newUIHandler(t, nil), newUIHandler(t, deny)
	tests := []struct {
		name           string
		h              http.Handler
		method, target string
		hdr            map[string]string
		wantCode       int
	}{
		{name: "health", h: open, method: "GET", target: "/healthz", wantCode: 200},
		{name: "api", h: open, method: "GET", target: "/api/v1/sources", wantCode: 200},
		{name: "ui", h: open, method: "GET", target: "/", wantCode: 200},
		{name: "unknown api", h: open, method: "GET", target: "/api/v2/x", wantCode: 404},
		{name: "unauthenticated", h: denied, method: "GET", target: "/api/v1/alerts", wantCode: 401},
		{
			name: "cross-origin", h: open, method: "POST", target: webhookPath, wantCode: 403,
			hdr: map[string]string{"Authorization": "Bearer s3cret", "Sec-Fetch-Site": "cross-site"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := do(tc.h, tc.method, tc.target, tc.hdr)
			if w.Code != tc.wantCode {
				t.Errorf("%s %s = %d, want %d", tc.method, tc.target, w.Code, tc.wantCode)
			}
			if got := w.Header().Get("Content-Security-Policy"); got != wantCSP {
				t.Errorf("Content-Security-Policy = %q, want %q", got, wantCSP)
			}
			if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
		})
	}
}

// TestAPINoStore checks that every answer under /api/, its errors included,
// stays out of the browser cache, and that the UI keeps its own caching.
func TestAPINoStore(t *testing.T) {
	deny := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
	}
	handler := func(auth func(http.Handler) http.Handler) http.Handler {
		o := testOptions(t, pingerStub{}, auth)
		o.UI = fstest.MapFS{
			"index.html":    {Data: []byte(indexHTML)},
			"assets/app.js": {Data: []byte("console.log(1)")},
		}
		o.AuthRoutes = func(mux *http.ServeMux) {
			mux.HandleFunc("GET /api/v1/auth/me", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) })
		}
		m, _ := New(o)
		return m
	}
	open, denied := handler(nil), handler(deny)
	tests := []struct {
		name           string
		h              http.Handler
		method, target string
		hdr            map[string]string
		wantCode       int
		want           string
	}{
		{name: "auth me", h: open, method: "GET", target: "/api/v1/auth/me", wantCode: 401, want: "no-store"},
		{name: "api", h: open, method: "GET", target: "/api/v1/sources", wantCode: 200, want: "no-store"},
		{name: "unknown api", h: open, method: "GET", target: "/api/v2/x", wantCode: 404, want: "no-store"},
		{name: "unauthenticated", h: denied, method: "GET", target: "/api/v1/alerts", wantCode: 401, want: "no-store"},
		{
			name: "cross-origin", h: open, method: "POST", target: webhookPath, wantCode: 403, want: "no-store",
			hdr: map[string]string{"Authorization": "Bearer s3cret", "Sec-Fetch-Site": "cross-site"},
		},
		{name: "asset", h: open, method: "GET", target: "/assets/app.js", wantCode: 200, want: "public, max-age=31536000, immutable"},
		{name: "ui", h: open, method: "GET", target: "/alerts/5", wantCode: 200, want: "no-cache"},
		{name: "health", h: open, method: "GET", target: "/healthz", wantCode: 200, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := do(tc.h, tc.method, tc.target, tc.hdr)
			if w.Code != tc.wantCode {
				t.Errorf("%s %s = %d, want %d", tc.method, tc.target, w.Code, tc.wantCode)
			}
			if got := w.Header().Get("Cache-Control"); got != tc.want {
				t.Errorf("%s %s Cache-Control = %q, want %q", tc.method, tc.target, got, tc.want)
			}
		})
	}
}

func TestSPADoesNotServeAPI(t *testing.T) {
	m := newUIHandler(t, nil)
	for _, target := range []string{"/api/v1/nope", "/api/v2/x", "/api/"} {
		w := do(m, "GET", target, nil)
		if w.Code != 404 || w.Body.String() == indexHTML {
			t.Errorf("GET %s = %d %q, want a 404 that is not the app", target, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("GET %s Content-Type = %q, want application/json", target, got)
		}
	}
	if w := do(m, "GET", "/api", nil); w.Code == 200 || w.Body.String() == indexHTML {
		t.Errorf("GET /api = %d %q, want anything but the app", w.Code, w.Body.String())
	}
	if got := do(m, "POST", "/api/v1/alerts/5", nil).Code; got != 405 {
		t.Errorf("POST /api/v1/alerts/5 = %d, want 405", got)
	}
}

func TestNoUIWithoutFS(t *testing.T) {
	m, _ := newHandlers(t, pingerStub{}, nil)
	if got := do(m, "GET", "/", nil).Code; got != 404 {
		t.Errorf("GET / without UI = %d, want 404", got)
	}
}

func (storeFake) AlertMetricsOf(context.Context, int64) (store.AlertMetrics, error) {
	return store.AlertMetrics{}, store.ErrNotFound
}

func (storeFake) AlertResourcesOf(context.Context, int64) (store.AlertResources, error) {
	return store.AlertResources{}, store.ErrNotFound
}

func (storeFake) SaveAlertResources(context.Context, int64, store.AlertResources) error { return nil }

func (storeFake) Rules(context.Context, string) ([]store.Rule, error) { return nil, nil }

func (storeFake) RuleSources(context.Context) ([]store.RuleSource, error) { return nil, nil }

func (storeFake) BrokenRuleCount(context.Context) (int, error) { return 0, nil }

func (storeFake) ResolvedCounts(context.Context, time.Time) (map[string]int, error) { return nil, nil }

func (storeFake) Noisy(context.Context, time.Time, int) ([]store.NoisyRow, error) { return nil, nil }

func (storeFake) Nearby(context.Context, store.Alert, time.Time, time.Time, int) ([]store.Alert, error) {
	return nil, nil
}

func (storeFake) StartedByCluster(context.Context, string, time.Time, time.Time) (map[string]int, error) {
	return nil, nil
}

func (storeFake) Earlier(context.Context, store.Alert, int) ([]store.Alert, error) { return nil, nil }

func (storeFake) EarlierStats(context.Context, store.Alert) (store.EarlierStats, error) {
	return store.EarlierStats{}, nil
}

func (storeFake) StartsOf(context.Context, string, string, time.Time, time.Time) ([]time.Time, error) {
	return nil, nil
}

func (storeFake) Firings(context.Context, string, string, time.Time) ([]store.Alert, error) {
	return nil, nil
}

func (storeFake) CountFirings(context.Context, string, string) (int, error) { return 0, nil }

// TestRequestDeadline checks that API and auth handlers, and so the database
// queries under them, run with a deadline below the server's 60 s
// WriteTimeout and above the 50 s of the graph and logs handlers.
func TestRequestDeadline(t *testing.T) {
	left := map[string]time.Duration{}
	record := func(name string, r *http.Request) {
		if dl, ok := r.Context().Deadline(); ok {
			left[name] = time.Until(dl)
		}
	}
	o := testOptions(t, pingerStub{}, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			record("api", r)
			h.ServeHTTP(w, r)
		})
	})
	o.AuthRoutes = func(mux *http.ServeMux) {
		mux.HandleFunc("POST /api/v1/auth/login", func(_ http.ResponseWriter, r *http.Request) { record("login", r) })
	}
	m, _ := New(o)
	do(m, "GET", "/api/v1/alerts", nil)
	do(m, "POST", "/api/v1/auth/login", nil)
	for _, name := range []string{"api", "login"} {
		if d, ok := left[name]; !ok || d <= 50*time.Second || d > 55*time.Second {
			t.Errorf("%s: deadline in %v (set %v), want in (50s, 55s]", name, d, ok)
		}
	}
}
