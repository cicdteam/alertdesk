// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package prom

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"
)

func newTestClient(t *testing.T, srv *httptest.Server, mod func(*Options)) *Client {
	t.Helper()
	o := Options{Name: "prod-1", URL: srv.URL, Timeout: 5 * time.Second, Concurrency: 2}
	if mod != nil {
		mod(&o)
	}
	c, err := New(o, NewMetrics(prometheus.NewRegistry()))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return c
}

func serveFile(t *testing.T, name string, got *url.Values) *httptest.Server {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got != nil {
			*got = r.URL.Query()
			if r.Header.Get("Accept") != "application/json" {
				t.Errorf("Accept = %q, want application/json", r.Header.Get("Accept"))
			}
			if r.Method != http.MethodGet {
				t.Errorf("method = %s, want GET", r.Method)
			}
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

var t0 = time.Unix(1700000000, 0)

func TestQueryRange(t *testing.T) {
	var q url.Values
	srv := serveFile(t, "query_range.json", &q)
	c := newTestClient(t, srv, nil)
	got, err := c.QueryRange(context.Background(), "up", t0, t0.Add(time.Hour), 15*time.Second)
	if err != nil {
		t.Fatalf("QueryRange() error = %v", err)
	}
	want := []Series{{Labels: map[string]string{"__name__": "up", "job": "api"}, Points: [][2]float64{{1700000000, 1.5}}}}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("QueryRange() mismatch (-want +got):\n%s", d)
	}
	for k, v := range map[string]string{"query": "up", "start": "1700000000", "end": "1700003600", "step": "15"} {
		if q.Get(k) != v {
			t.Errorf("param %s = %q, want %q", k, q.Get(k), v)
		}
	}
}

// A VictoriaMetrics cluster without one of its storage nodes answers with what
// the others have.
func TestQueryRangePartial(t *testing.T) {
	c := newTestClient(t, serveFile(t, "query_range_partial.json", nil), nil)
	got, err := c.QueryRange(context.Background(), "up", t0, t0.Add(time.Hour), 15*time.Second)
	if !errors.Is(err, ErrPartial) {
		t.Errorf("QueryRange() error = %v, want %v", err, ErrPartial)
	}
	want := []Series{{Labels: map[string]string{"job": "api"}, Points: [][2]float64{{1700000000, 1.5}}}}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("QueryRange() mismatch (-want +got):\n%s", d)
	}
}

func TestQueryRangeSendsExtraLabels(t *testing.T) {
	var q url.Values
	srv := serveFile(t, "query_range.json", &q)
	c := newTestClient(t, srv, func(o *Options) { o.ExtraLabels = []string{"cluster=prod-1"} })
	if _, err := c.QueryRange(context.Background(), "up", t0, t0.Add(time.Hour), 15*time.Second); err != nil {
		t.Fatal(err)
	}
	if d := cmp.Diff([]string{"cluster=prod-1"}, q["extra_label"]); d != "" {
		t.Errorf("extra_label mismatch (-want +got):\n%s", d)
	}
	c = newTestClient(t, srv, nil)
	if _, err := c.QueryRange(context.Background(), "up", t0, t0.Add(time.Hour), 15*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, ok := q["extra_label"]; ok {
		t.Errorf("extra_label present without ExtraLabels: %v", q["extra_label"])
	}
}

func TestQueryRangeRefusesHeavy(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { n.Add(1) }))
	defer srv.Close()
	c := newTestClient(t, srv, nil)
	for _, tc := range []struct {
		name       string
		span, step time.Duration
	}{
		{"span over 7h", 7*time.Hour + time.Minute, 30 * time.Second},
		{"step below span/1100", time.Hour, 3 * time.Second},
		{"step below 10s", time.Hour, 5 * time.Second},
		{"step below span/1100 at 10s", 7 * time.Hour, 20 * time.Second},
		{"step over span", time.Hour, time.Hour + time.Second},
		{"step of decades", time.Hour, 249609 * time.Hour},
	} {
		_, err := c.QueryRange(context.Background(), "up", t0, t0.Add(tc.span), tc.step)
		if !errors.Is(err, ErrTooHeavy) {
			t.Errorf("%s: error = %v, want ErrTooHeavy", tc.name, err)
		}
	}
	_, err := c.QueryRange(context.Background(), "up", t0, t0, 15*time.Second)
	if err == nil || errors.Is(err, ErrTooHeavy) {
		t.Errorf("empty range: error = %v, want non-ErrTooHeavy error", err)
	}
	if n.Load() != 0 {
		t.Errorf("server saw %d requests, want 0", n.Load())
	}
}

func TestQueryRangeError(t *testing.T) {
	long := strings.Repeat("x", 2000)
	for _, tc := range []struct {
		name   string
		code   int
		body   string
		want   string
		maxLen int
	}{
		{"prometheus error", 422, `{"status":"error","errorType":"bad_data","error":"parse error"}`, "bad_data: parse error", 0},
		{"html", 503, "<html>unavailable</html>", "503", 0},
		{"long", 500, long, "500", 700},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.code)
			w.Write([]byte(tc.body))
		}))
		c := newTestClient(t, srv, nil)
		_, err := c.QueryRange(context.Background(), "up", t0, t0.Add(time.Hour), 15*time.Second)
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want containing %q", tc.name, err, tc.want)
			continue
		}
		if tc.maxLen > 0 && len(err.Error()) > tc.maxLen {
			t.Errorf("%s: error length = %d, want <= %d", tc.name, len(err.Error()), tc.maxLen)
		}
		if strings.Contains(err.Error(), "query=") || strings.Contains(err.Error(), srv.URL) {
			t.Errorf("%s: error leaks URL: %v", tc.name, err)
		}
	}
}

// The callers tell a backend that hangs from one that answers with an error.
func TestQueryRangeTimeout(t *testing.T) {
	for _, tc := range []struct {
		name string
		sent string // before it hangs
	}{
		{name: "before the headers"},
		{name: "in the body", sent: `{"status":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.sent != "" {
					_, _ = w.Write([]byte(tc.sent))
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			t.Cleanup(srv.Close)
			c := newTestClient(t, srv, func(o *Options) { o.Timeout = 20 * time.Millisecond })
			_, err := c.QueryRange(context.Background(), "up", t0, t0.Add(time.Hour), 15*time.Second)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("QueryRange() error = %v, want %v", err, context.DeadlineExceeded)
			}
		})
	}
}

func TestQueryRangeConnectionErrorHasNoURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	c := newTestClient(t, srv, nil)
	srv.Close()
	_, err := c.QueryRange(context.Background(), "up", t0, t0.Add(time.Hour), 15*time.Second)
	if err == nil || strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), "query=") {
		t.Errorf("error = %v, want an error without the URL", err)
	}
}

func TestQueryRangeBodyLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[],"pad":"`))
		chunk := []byte(strings.Repeat("a", 1<<20))
		for range 17 {
			w.Write(chunk)
		}
		w.Write([]byte(`"}}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, nil)
	if _, err := c.QueryRange(context.Background(), "up", t0, t0.Add(time.Hour), 15*time.Second); err == nil {
		t.Error("QueryRange() error = nil, want a body too large error")
	}
}

func TestQueryRangeConcurrency(t *testing.T) {
	var cur, peak atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		cur.Add(-1)
		w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, func(o *Options) { o.Concurrency = 2 })
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.QueryRange(context.Background(), "up", t0, t0.Add(time.Hour), 15*time.Second); err != nil {
				t.Errorf("QueryRange() error = %v", err)
			}
		}()
	}
	time.Sleep(200 * time.Millisecond)
	if got := cur.Load(); got != 2 {
		t.Errorf("in flight = %d, want 2", got)
	}
	close(release)
	wg.Wait()
	if got := peak.Load(); got != 2 {
		t.Errorf("peak in flight = %d, want 2", got)
	}
}

func TestRulesVmalertAndPrometheus(t *testing.T) {
	alertLabels := map[string]map[string]string{
		"rules_prometheus.json": {"alertname": "HighErrors", "pod": "api-1"},
		"rules_vmalert.json":    {"alertgroup": "api", "alertname": "HighErrors", "pod": "api-1"}, // vmalert adds alertgroup
	}
	want := []RuleGroup{{Name: "api", File: "/etc/rules/api.yml", Rules: []APIRule{
		{
			Type: "alerting", Name: "HighErrors", Query: "rate(errors_total[5m]) > 1", Duration: 5 * time.Minute,
			Labels: map[string]string{"severity": "page"}, Annotations: map[string]string{"summary": "errors"},
			State: "firing", Health: "ok",
			LastEvaluation: time.Date(2026, 12, 18, 10, 5, 0, 500000000, time.UTC),
			Alerts:         []APIAlert{{State: "firing"}},
		},
		{
			Type: "recording", Name: "job:errors:rate5m", Query: "rate(errors_total[5m])", Health: "ok",
			Labels:         map[string]string{},
			LastEvaluation: time.Date(2026, 12, 18, 10, 5, 0, 0, time.UTC),
		},
	}}}
	for _, f := range []string{"rules_prometheus.json", "rules_vmalert.json"} {
		want[0].Rules[0].Alerts[0].Labels = alertLabels[f]
		var q url.Values
		srv := serveFile(t, f, &q)
		c := newTestClient(t, srv, nil)
		got, err := c.Rules(context.Background())
		if err != nil {
			t.Fatalf("%s: Rules() error = %v", f, err)
		}
		if d := cmp.Diff(want, got); d != "" {
			t.Errorf("%s: Rules() mismatch (-want +got):\n%s", f, d)
		}
		if q.Get("type") != "alert" {
			t.Errorf("%s: type param = %q, want alert", f, q.Get("type"))
		}
	}
}

// Postgres takes no NUL, in a label or anywhere else.
func TestNULReplaced(t *testing.T) {
	// The second value is a backslash followed by "u0000", not a NUL.
	const text = `"a\u0000b\\\u0000c\\u0000"`
	want := "a\uFFFDb\\\uFFFDc\\u0000"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/rules") {
			fmt.Fprintf(w, `{"status":"success","data":{"groups":[{"name":%[1]s,"rules":[{"type":"alerting","name":%[1]s,
				"annotations":{"summary":%[1]s},"alerts":[{"labels":{"path":%[1]s},"state":"firing"}]}]}]}}`, text)
			return
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"path":%s},"values":[[1700000000,"1"]]}]}}`, text)
	}))
	defer srv.Close()
	c := newTestClient(t, srv, nil)

	groups, err := c.Rules(context.Background())
	if err != nil {
		t.Fatalf("Rules() error = %v", err)
	}
	wantGroups := []RuleGroup{{Name: want, Rules: []APIRule{{
		Type: "alerting", Name: want, Annotations: map[string]string{"summary": want},
		Alerts: []APIAlert{{Labels: map[string]string{"path": want}, State: "firing"}},
	}}}}
	if d := cmp.Diff(wantGroups, groups); d != "" {
		t.Errorf("Rules() mismatch (-want +got):\n%s", d)
	}
	series, err := c.QueryRange(context.Background(), "up", t0, t0.Add(time.Hour), 15*time.Second)
	if err != nil {
		t.Fatalf("QueryRange() error = %v", err)
	}
	wantSeries := []Series{{Labels: map[string]string{"path": want}, Points: [][2]float64{{1700000000, 1}}}}
	if d := cmp.Diff(wantSeries, series); d != "" {
		t.Errorf("QueryRange() mismatch (-want +got):\n%s", d)
	}
}
