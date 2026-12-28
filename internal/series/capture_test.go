// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/prom"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/store"
	"github.com/cicdteam/alertdesk/internal/store/storetest"
)

type call struct {
	expr       string
	start, end time.Time
}

type querierStub struct {
	mu    sync.Mutex
	calls []call
	data  []prom.Series
	err   error
}

func (q *querierStub) QueryRange(_ context.Context, expr string, start, end time.Time, _ time.Duration) ([]prom.Series, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.calls = append(q.calls, call{expr, start, end})
	return q.data, q.err
}

var oneSeries = []prom.Series{{Labels: map[string]string{"pod": "p1"}, Points: [][2]float64{{1, 2}}}}

func sqlExec(t *testing.T, s *store.Store, q string, args ...any) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.ConnectConfig(ctx, s.ConnConfig())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	defer func() { _ = c.Close(ctx) }()
	if _, err := c.Exec(ctx, q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

func cfgOf(withRules, withMetrics bool) *config.Config {
	cl := config.Cluster{Name: "prod-1"}
	if withRules {
		cl.Rules = &config.Rules{URLs: []string{"https://vmalert.example.com"}}
	}
	if withMetrics {
		cl.Metrics = &config.Metrics{Concurrency: 2}
	}
	return &config.Config{RulesInterval: time.Minute, Clusters: []config.Cluster{cl}}
}

func newAlert(t *testing.T, s *store.Store, status store.Status, starts, ends time.Time) int64 {
	t.Helper()
	return newAlertLabels(t, s, status, starts, ends, map[string]string{"alertname": "HighErrors", "pod": "p1", "severity": "warning"})
}

func newAlertLabels(t *testing.T, s *store.Store, status store.Status, starts, ends time.Time, labels map[string]string) int64 {
	t.Helper()
	a := store.Alert{
		Source: "src", Cluster: "prod-1", Fingerprint: "fp", Alertname: "HighErrors", Severity: "warning",
		Status: status, StartsAt: starts, EndsAt: ends, Labels: labels, Annotations: map[string]string{},
	}
	res, err := s.UpsertAlerts(context.Background(), []store.Alert{a}, store.UpsertOptions{Origin: store.OriginWebhook})
	if err != nil {
		t.Fatalf("UpsertAlerts() = %v", err)
	}
	return res[0].ID
}

func putRule(t *testing.T, s *store.Store) {
	t.Helper()
	putRuleExpr(t, s, "rate(errors_total[5m]) > 0.5")
}

func putRuleExpr(t *testing.T, s *store.Store, expr string) {
	t.Helper()
	r := store.Rule{
		Cluster: "prod-1", Group: "g", Name: "HighErrors", Expr: expr,
		Labels: map[string]string{"severity": "warning"}, Annotations: map[string]string{},
		Active: []map[string]string{{"alertname": "HighErrors", "pod": "p1", "severity": "warning"}},
	}
	if err := s.ReplaceRules(context.Background(), store.RuleOrigin{Cluster: "prod-1"}, dbNow(t, s), []store.Rule{r}); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
}

func run(t *testing.T, c *series.Capturer) {
	t.Helper()
	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce() = %v", err)
	}
}

func metricsOf(t *testing.T, s *store.Store, id int64) store.AlertMetrics {
	t.Helper()
	m, err := s.AlertMetricsOf(context.Background(), id)
	if err != nil {
		t.Fatalf("AlertMetricsOf() = %v", err)
	}
	return m
}

func newCapturer(cfg *config.Config, s *store.Store, q series.Querier) *series.Capturer {
	return series.NewCapturer(cfg, s, map[string]series.Querier{"prod-1": q}, series.NewMetrics(prometheus.NewRegistry()))
}

func TestCapturerFireStoresRuleAndPoints(t *testing.T) {
	s := storetest.New(t)
	starts := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	id := newAlert(t, s, store.StatusFiring, starts, time.Time{})
	putRule(t, s)
	q := &querierStub{data: oneSeries}
	run(t, newCapturer(cfgOf(true, true), s, q))

	m := metricsOf(t, s, id)
	if m.Status != store.MetricsOK {
		t.Fatalf("status = %q (%s), want ok", m.Status, m.Reason)
	}
	var rule series.AlertRule
	if err := json.Unmarshal(m.Rule, &rule); err != nil || rule.MatchBy != "labels" {
		t.Errorf("rule = %+v (%v), want match_by labels", rule, err)
	}
	var g series.Graph
	if err := json.Unmarshal(m.Fire, &g); err != nil || len(g.Windows) != 1 {
		t.Fatalf("fire = %+v (%v), want one window", g, err)
	}
	if len(q.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(q.calls))
	}
	if want := series.Filter("rate(errors_total[5m])", rule.SeriesLabels); q.calls[0].expr != want {
		t.Errorf("expr = %q, want %q", q.calls[0].expr, want)
	}
	if want := starts.Add(-30 * time.Minute); !q.calls[0].start.Equal(want) {
		t.Errorf("start = %v, want %v", q.calls[0].start, want)
	}
	if m.TailDone {
		t.Error("TailDone = true for a firing alert")
	}
}

func TestCapturerWaitsForRulesPoll(t *testing.T) {
	s := storetest.New(t)
	id := newAlert(t, s, store.StatusFiring, time.Now().Add(-time.Minute), time.Time{})
	c := newCapturer(cfgOf(true, true), s, &querierStub{})
	run(t, c)
	if m := metricsOf(t, s, id); m.Status != store.MetricsPending || m.Attempts != 0 {
		t.Errorf("fresh alert: status %q attempts %d, want pending 0", m.Status, m.Attempts)
	}
	sqlExec(t, s, "UPDATE alerts SET received_at = now() - interval '4 minutes'")
	sqlExec(t, s, "UPDATE alert_metrics SET next_at = now()")
	run(t, c)
	if m := metricsOf(t, s, id); m.Status != store.MetricsPending || m.Attempts != 0 {
		t.Errorf("old alert, rules not read since enqueue: status %q attempts %d, want pending 0", m.Status, m.Attempts)
	}
	if err := s.ReplaceRules(context.Background(), store.RuleOrigin{Cluster: "prod-1"}, dbNow(t, s), nil); err != nil {
		t.Fatalf("ReplaceRules() = %v", err)
	}
	sqlExec(t, s, "UPDATE alert_metrics SET next_at = now()")
	run(t, c)
	if m := metricsOf(t, s, id); m.Status != store.MetricsNoRule || !m.TailDone || m.Reason == rulesNotRead {
		t.Errorf("old alert, rules read: status %q tailDone %v reason %q, want no_rule true", m.Status, m.TailDone, m.Reason)
	}
}

const rulesNotRead = "rules source not read"

func TestCapturerGivesUpWaitingForRulesRead(t *testing.T) {
	s := storetest.New(t)
	id := newAlert(t, s, store.StatusFiring, time.Now().Add(-2*time.Hour), time.Time{})
	sqlExec(t, s, "UPDATE alerts SET received_at = now() - interval '2 hours'")
	c := newCapturer(cfgOf(true, true), s, &querierStub{})
	run(t, c)
	if m := metricsOf(t, s, id); m.Status != store.MetricsPending {
		t.Fatalf("status %q, want pending", m.Status)
	}
	sqlExec(t, s, "UPDATE alert_metrics SET next_at = now(), created_at = now() - interval '61 minutes'")
	run(t, c)
	if m := metricsOf(t, s, id); m.Status != store.MetricsNoRule || m.Reason != rulesNotRead {
		t.Errorf("status %q reason %q, want no_rule %q", m.Status, m.Reason, rulesNotRead)
	}
}

func TestCapturerShortAlertGetsFireAndTail(t *testing.T) {
	s := storetest.New(t)
	now := time.Now().Truncate(time.Second)
	starts := now.Add(-7 * time.Minute)
	ends := now.Add(-2 * time.Minute)
	id := newAlert(t, s, store.StatusResolved, starts, ends)
	putRule(t, s)
	q := &querierStub{data: oneSeries}
	c := newCapturer(cfgOf(true, true), s, q)
	run(t, c)
	m := metricsOf(t, s, id)
	if m.Status != store.MetricsOK || len(m.Fire) == 0 || m.TailDone {
		t.Fatalf("after first run: status %q fire %d tailDone %v", m.Status, len(m.Fire), m.TailDone)
	}
	newEnds := time.Now().Add(-16 * time.Minute).Truncate(time.Second)
	sqlExec(t, s, "UPDATE alerts SET ends_at = $1", newEnds)
	run(t, c)
	m = metricsOf(t, s, id)
	if !m.TailDone || len(m.Tail) == 0 {
		t.Fatalf("after second run: tailDone %v tail %d", m.TailDone, len(m.Tail))
	}
	var g series.Graph
	if err := json.Unmarshal(m.Tail, &g); err != nil || len(g.Windows) != 1 {
		t.Fatalf("tail = %+v (%v)", g, err)
	}
	w := g.Windows[0]
	if !w.Start.Equal(starts.Add(-30*time.Minute)) || !w.End.Equal(newEnds.Add(15*time.Minute)) {
		t.Errorf("tail window = [%v, %v], want [startsAt-30m, endsAt+15m]", w.Start, w.End)
	}
}

func TestCapturerRetriesThenFails(t *testing.T) {
	s := storetest.New(t)
	id := newAlert(t, s, store.StatusFiring, time.Now().Add(-10*time.Minute), time.Time{})
	putRule(t, s)
	q := &querierStub{err: errors.New("boom")}
	c := newCapturer(cfgOf(true, true), s, q)
	run(t, c)
	m := metricsOf(t, s, id)
	if m.Attempts != 1 || m.Status != store.MetricsPending {
		t.Fatalf("after first run: attempts %d status %q, want 1 pending", m.Attempts, m.Status)
	}
	run(t, c) // not due for a minute
	if got := metricsOf(t, s, id).Attempts; got != 1 {
		t.Errorf("attempts after immediate rerun = %d, want 1", got)
	}
	if len(m.Rule) == 0 {
		t.Error("rule not stored on a query error")
	}
	sqlExec(t, s, "UPDATE alert_metrics SET attempts = 9, next_at = now()")
	run(t, c)
	m = metricsOf(t, s, id)
	if m.Status != store.MetricsFailed || m.TailDone || len(m.Rule) == 0 {
		t.Fatalf("status %q tailDone %v rule %d, want failed, tail still due, rule kept", m.Status, m.TailDone, len(m.Rule))
	}
	// The TSDB is back when the alert resolves: the tail recovers the points.
	q.err, q.data = nil, oneSeries
	sqlExec(t, s, "UPDATE alerts SET status = 'resolved', ends_at = now() - interval '16 minutes'")
	run(t, c)
	m = metricsOf(t, s, id)
	if m.Status != store.MetricsOK || !m.TailDone || m.Tail == nil || m.Reason != "" {
		t.Errorf("after tail: status %q tailDone %v tail %s reason %q, want ok with tail", m.Status, m.TailDone, m.Tail, m.Reason)
	}
}

func TestCapturerNoMetricsSource(t *testing.T) {
	s := storetest.New(t)
	id := newAlert(t, s, store.StatusFiring, time.Now().Add(-10*time.Minute), time.Time{})
	putRule(t, s)
	run(t, newCapturer(cfgOf(true, false), s, &querierStub{}))
	m := metricsOf(t, s, id)
	if m.Status != store.MetricsOK || len(m.Rule) == 0 || m.Fire != nil || m.Reason != "no metrics source" {
		t.Errorf("got status %q rule %d fire %s reason %q", m.Status, len(m.Rule), m.Fire, m.Reason)
	}
}

type rulesFailStub struct{ *store.Store }

func (rulesFailStub) RulesNamed(context.Context, string, string) ([]store.Rule, error) {
	return nil, errors.New("db down")
}

func TestCapturerRulesStoreErrorLeavesTaskUntouched(t *testing.T) {
	s := storetest.New(t)
	id := newAlert(t, s, store.StatusFiring, time.Now().Add(-10*time.Minute), time.Time{})
	c := series.NewCapturer(cfgOf(true, true), rulesFailStub{s}, map[string]series.Querier{"prod-1": &querierStub{}}, nil)
	if err := c.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce() = nil, want the store error")
	}
	if m := metricsOf(t, s, id); m.Status != store.MetricsPending || m.Attempts != 0 {
		t.Errorf("status %q attempts %d, want pending 0", m.Status, m.Attempts)
	}
}

func TestCapturerTailErrorRetriesThenGivesUp(t *testing.T) {
	s := storetest.New(t)
	now := time.Now().Truncate(time.Second)
	id := newAlert(t, s, store.StatusResolved, now.Add(-30*time.Minute), now.Add(-2*time.Minute))
	putRule(t, s)
	q := &querierStub{data: oneSeries}
	c := newCapturer(cfgOf(true, true), s, q)
	run(t, c)
	sqlExec(t, s, "UPDATE alerts SET ends_at = now() - interval '16 minutes'")
	q.err = errors.New("boom")
	run(t, c)
	m := metricsOf(t, s, id)
	if m.Attempts != 1 || m.TailDone || m.Status != store.MetricsOK {
		t.Fatalf("after first tail error: attempts %d tailDone %v status %q, want 1 false ok", m.Attempts, m.TailDone, m.Status)
	}
	sqlExec(t, s, "UPDATE alert_metrics SET attempts = 9, next_at = now()")
	run(t, c)
	m = metricsOf(t, s, id)
	if !m.TailDone || m.Status != store.MetricsOK || m.Reason == "" || m.Tail != nil {
		t.Errorf("after last tail error: tailDone %v status %q reason %q tail %s", m.TailDone, m.Status, m.Reason, m.Tail)
	}
}

func TestCapturerLateResolvedStoresFireAndTail(t *testing.T) {
	s := storetest.New(t)
	now := time.Now().Truncate(time.Second)
	id := newAlert(t, s, store.StatusResolved, now.Add(-40*time.Minute), now.Add(-2*time.Minute))
	if _, err := s.EnqueueMetrics(context.Background()); err != nil { // pending row, then the alert ages
		t.Fatalf("EnqueueMetrics() = %v", err)
	}
	sqlExec(t, s, "UPDATE alerts SET ends_at = $1", now.Add(-16*time.Minute))
	putRule(t, s)
	q := &querierStub{data: oneSeries}
	run(t, newCapturer(cfgOf(true, true), s, q))
	m := metricsOf(t, s, id)
	if m.Status != store.MetricsOK || !m.TailDone || len(m.Fire) == 0 || string(m.Fire) != string(m.Tail) {
		t.Fatalf("status %q tailDone %v fire==tail %v", m.Status, m.TailDone, string(m.Fire) == string(m.Tail))
	}
	if len(q.calls) != 1 || !q.calls[0].end.Equal(now.Add(-16*time.Minute).Add(15*time.Minute)) {
		t.Errorf("calls = %+v, want one ending at endsAt+15m", q.calls)
	}
}

func TestCapturerTailRetryKeepsReason(t *testing.T) {
	s := storetest.New(t)
	now := time.Now().Truncate(time.Second)
	id := newAlert(t, s, store.StatusResolved, now.Add(-30*time.Minute), now.Add(-2*time.Minute))
	putRule(t, s)
	q := &querierStub{data: oneSeries}
	c := newCapturer(cfgOf(true, true), s, q)
	run(t, c)
	sqlExec(t, s, "UPDATE alerts SET ends_at = now() - interval '16 minutes'")
	q.err = errors.New("boom")
	run(t, c)
	if m := metricsOf(t, s, id); m.Reason != "" || m.Attempts != 1 {
		t.Fatalf("after tail error: reason %q attempts %d, want empty 1", m.Reason, m.Attempts)
	}
	q.err = nil
	sqlExec(t, s, "UPDATE alert_metrics SET next_at = now()")
	run(t, c)
	m := metricsOf(t, s, id)
	if m.Reason != "" || m.Tail == nil || !m.TailDone || m.Status != store.MetricsOK {
		t.Errorf("after tail success: reason %q tail %s tailDone %v status %q", m.Reason, m.Tail, m.TailDone, m.Status)
	}
}

func TestCapturerNoSeriesThenTail(t *testing.T) {
	s := storetest.New(t)
	now := time.Now().Truncate(time.Second)
	id := newAlert(t, s, store.StatusResolved, now.Add(-30*time.Minute), now.Add(-2*time.Minute))
	putRule(t, s)
	q := &querierStub{}
	c := newCapturer(cfgOf(true, true), s, q)
	run(t, c)
	m := metricsOf(t, s, id)
	if len(q.calls) != 1 || m.Status != store.MetricsNoSeries || m.Reason != "no series matched "+q.calls[0].expr || m.Fire != nil || len(m.Rule) == 0 {
		t.Fatalf("status %q reason %q fire %s rule %d", m.Status, m.Reason, m.Fire, len(m.Rule))
	}
	sqlExec(t, s, "UPDATE alerts SET ends_at = now() - interval '16 minutes'")
	q.data = oneSeries
	run(t, c)
	m = metricsOf(t, s, id)
	if m.Status != store.MetricsOK || m.Tail == nil || !m.TailDone {
		t.Errorf("after tail: status %q tail %s tailDone %v", m.Status, m.Tail, m.TailDone)
	}
}

func TestCapturerRefusedRuleIsTerminal(t *testing.T) {
	s := storetest.New(t)
	id := newAlert(t, s, store.StatusFiring, time.Now().Add(-10*time.Minute), time.Time{})
	putRuleExpr(t, s, "rate(errors_total[30d]) > 0.5")
	q := &querierStub{data: oneSeries}
	run(t, newCapturer(cfgOf(true, true), s, q))
	m := metricsOf(t, s, id)
	if len(q.calls) != 0 {
		t.Errorf("calls = %+v, want none", q.calls)
	}
	if m.Status != store.MetricsFailed || !m.TailDone || m.Attempts != 0 || len(m.Rule) == 0 || !strings.HasPrefix(m.Reason, "graph refused") {
		t.Errorf("status %q tailDone %v attempts %d rule %d reason %q, want failed, terminal, rule kept, refusal reason",
			m.Status, m.TailDone, m.Attempts, len(m.Rule), m.Reason)
	}
}

func TestCapturerSkipsExcludedNamespace(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels map[string]string
		skip   bool
	}{
		{name: "namespace", labels: map[string]string{"namespace": "vault"}, skip: true},
		{name: "exported_namespace", labels: map[string]string{"namespace": "monitoring", "exported_namespace": "vault"}, skip: true},
		{name: "alias", labels: map[string]string{"kubernetes_namespace": "vault"}, skip: true},
		// The effective namespace is exported_namespace first, as in the snapshot:
		// a 5xx alert scraped in an excluded ingress namespace is about shop.
		{name: "excluded scraper", labels: map[string]string{"namespace": "ingress-nginx", "exported_namespace": "shop"}},
	} {
		s := storetest.New(t)
		lbls := map[string]string{"alertname": "HighErrors", "pod": "vault-0", "severity": "warning"}
		maps.Copy(lbls, tc.labels)
		id := newAlertLabels(t, s, store.StatusFiring, time.Now().Add(-10*time.Minute), time.Time{}, lbls)
		putRule(t, s)
		cfg := cfgOf(true, true)
		cfg.Clusters[0].ExcludeNamespaces = []string{"vault", "ingress-nginx"}
		cfg.Snapshot.LabelAliases = map[string][]string{"namespace": {"kubernetes_namespace"}}
		q := &querierStub{data: oneSeries}
		run(t, newCapturer(cfg, s, q))
		m := metricsOf(t, s, id)
		switch {
		case tc.skip && (len(q.calls) != 0 || m.Status != store.MetricsNoRule || !m.TailDone || m.Rule != nil || m.Reason != "excluded namespace"):
			t.Errorf("%s: calls %d status %q tailDone %v rule %s reason %q, want no query, no_rule, terminal, no rule, excluded namespace",
				tc.name, len(q.calls), m.Status, m.TailDone, m.Rule, m.Reason)
		case !tc.skip && (len(q.calls) != 1 || m.Status != store.MetricsOK):
			t.Errorf("%s: calls %d status %q reason %q, want one query, ok", tc.name, len(q.calls), m.Status, m.Reason)
		}
	}
}

// TestCapturerTailRefusalIsTerminal: a "[Ni]" window grows with the step, so
// a rule that passed at fire time can be refused for the longer tail span.
func TestCapturerTailRefusalIsTerminal(t *testing.T) {
	s := storetest.New(t)
	now := time.Now().Truncate(time.Second)
	id := newAlert(t, s, store.StatusResolved, now.Add(-30*time.Minute), now.Add(-2*time.Minute))
	putRuleExpr(t, s, "max_over_time(errors_total[300i]) > 0.5") // 50m at the fire window's 10s step
	q := &querierStub{data: oneSeries}
	c := newCapturer(cfgOf(true, true), s, q)
	run(t, c)
	if m := metricsOf(t, s, id); m.Status != store.MetricsOK || m.TailDone || len(q.calls) != 1 {
		t.Fatalf("after fire: status %q tailDone %v calls %d, want ok, tail due, 1 call", m.Status, m.TailDone, len(q.calls))
	}
	// A 5h alert: the tail window's 40s step makes the rule window 200m, the raised step 100h.
	sqlExec(t, s, "UPDATE alerts SET starts_at = now() - interval '5 hours', ends_at = now() - interval '16 minutes'")
	run(t, c)
	m := metricsOf(t, s, id)
	if len(q.calls) != 1 {
		t.Errorf("calls = %d, want no tail query", len(q.calls))
	}
	if !m.TailDone || m.Attempts != 0 || m.Status != store.MetricsOK || !strings.HasPrefix(m.Reason, "tail not captured: graph refused") {
		t.Errorf("after tail: tailDone %v attempts %d status %q reason %q, want done at once, ok kept, refusal reason",
			m.TailDone, m.Attempts, m.Status, m.Reason)
	}
}

// dbNow returns the database time.
func dbNow(t *testing.T, s *store.Store) time.Time {
	t.Helper()
	now, err := s.Now(context.Background())
	if err != nil {
		t.Fatalf("Now() = %v", err)
	}
	return now
}

// TestCaptureBadDataLeavesQueue: a graph that Postgres refuses ends its row
// with a reason instead of being due, and first in the queue, for ever.
func TestCaptureBadDataLeavesQueue(t *testing.T) {
	s := storetest.New(t)
	putRule(t, s)
	id := newAlert(t, s, store.StatusFiring, time.Now().Add(-time.Minute), time.Time{})
	bad := &querierStub{data: []prom.Series{{Labels: map[string]string{"pod": "p\x00"}, Points: [][2]float64{{1, 2}}}}}
	c := series.NewCapturer(cfgOf(true, true), s, map[string]series.Querier{"prod-1": bad}, nil)
	run(t, c)
	m := metricsOf(t, s, id)
	if m.Status != store.MetricsFailed || !m.TailDone || m.Reason != "graph not stored: refused by the database" {
		t.Errorf("metrics = %+v, want failed for good, without the words of Postgres", m)
	}
}

// TestCaptureBadTailKeepsFire: the tail that Postgres refuses is dropped, the
// graph of the fire time stays.
func TestCaptureBadTailKeepsFire(t *testing.T) {
	s := storetest.New(t)
	putRule(t, s)
	id := newAlert(t, s, store.StatusFiring, time.Now().Add(-time.Hour), time.Time{})
	q := &querierStub{data: oneSeries}
	c := series.NewCapturer(cfgOf(true, true), s, map[string]series.Querier{"prod-1": q}, nil)
	run(t, c)
	sqlExec(t, s, "UPDATE alerts SET status='resolved', ends_at=now() - interval '16 minutes' WHERE id=$1", id)
	q.data = []prom.Series{{Labels: map[string]string{"pod": "p\x00"}, Points: [][2]float64{{1, 2}}}}
	run(t, c)
	m := metricsOf(t, s, id)
	if m.Status != store.MetricsOK || m.Fire == nil || m.Tail != nil || !m.TailDone || m.Reason != "tail not captured: graph not stored: refused by the database" {
		t.Errorf("metrics = %+v, want ok with the fire graph and the reason of the tail", m)
	}
}
