// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/prom"
	"github.com/cicdteam/alertdesk/internal/rules"
	"github.com/cicdteam/alertdesk/internal/snapshot"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	captureEvery   = 15 * time.Second
	captureBatch   = 50 // of one cluster
	captureWorkers = 2  // of a queue without a metrics backend
	addressQueries = 4  // at once to one host and port, over all clusters
	maxAttempts    = 10
	queryRetry     = time.Minute
	rulesWaitMult  = 3         // wait this many rules intervals for the poll to see a new alert
	rulesReadWait  = time.Hour // longest wait for every rules origin to be read after enqueue
)

// Store is the part of store.Store the capturer uses.
type Store interface {
	EnqueueMetrics(ctx context.Context) (int, error)
	DueMetrics(ctx context.Context, cluster string, limit int) ([]store.MetricsTask, error)
	DueMetricsBeside(ctx context.Context, clusters []string, limit int) ([]store.MetricsTask, error)
	SaveMetrics(ctx context.Context, alertID int64, u store.MetricsUpdate) error
	RulesNamed(ctx context.Context, cluster, name string) ([]store.Rule, error)
}

// Capturer stores the alert's rule and series points at fire time and after resolve.
type Capturer struct {
	cfg *config.Config
	st  Store
	q   map[string]Querier
	m   *Metrics
	log *slog.Logger
}

// NewCapturer returns a Capturer; q maps cluster name to its metrics backend, m may be nil.
func NewCapturer(cfg *config.Config, st Store, q map[string]Querier, m *Metrics) *Capturer {
	return &Capturer{cfg: cfg, st: st, q: q, m: m, log: slog.Default()}
}

// queue is the captures that wait for one another: those of one cluster, so that
// a metrics backend that is slow or hangs holds up only its own.
type queue struct {
	name    string  // for the log
	backend Querier // nil if there is none
	workers int
	due     func(ctx context.Context, limit int) ([]store.MetricsTask, error)
}

// queues returns a queue for every cluster the config names and one for the
// alerts of all others, as those stored before a cluster was renamed: these
// have no backend to wait for. The clusters whose metrics are at one host and
// port, as the tenants of a central VictoriaMetrics, share the slots of it.
func (c *Capturer) queues() []queue {
	names := c.cfg.ClusterNames()
	qs := make([]queue, 0, len(names)+1)
	slots := map[string]chan struct{}{} // by address
	for _, name := range names {
		q := queue{name: name, backend: c.q[name], workers: captureWorkers, due: func(ctx context.Context, limit int) ([]store.MetricsTask, error) {
			return c.st.DueMetrics(ctx, name, limit)
		}}
		if cl, _ := c.cfg.Cluster(name); cl.Metrics != nil && q.backend != nil {
			addr := address(cl.Metrics.URL)
			if slots[addr] == nil {
				slots[addr] = make(chan struct{}, addressQueries)
			}
			q.backend = slotQuerier{q.backend, slots[addr]}
			// More would hold a slot while they wait for the client.
			q.workers = min(addressQueries, cl.Metrics.Concurrency)
		}
		qs = append(qs, q)
	}
	return append(qs, queue{name: "(not in the config)", workers: captureWorkers, due: func(ctx context.Context, limit int) ([]store.MetricsTask, error) {
		return c.st.DueMetricsBeside(ctx, names, limit)
	}})
}

// address is the host and port of a metrics URL.
func address(metricsURL string) string {
	u, _ := url.Parse(metricsURL) // the config has checked it
	port := cmp.Or(u.Port(), map[string]string{"http": "80", "https": "443"}[u.Scheme])
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// Run enqueues new alerts every 15s until ctx is done and has every queue
// captured after that, each at its own pace: one still at work goes on, and
// starts again when it is done. Run returns after the last of them has stopped.
func (c *Capturer) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	var wakes []chan struct{}
	for _, q := range c.queues() {
		wake := make(chan struct{}, 1)
		wakes = append(wakes, wake)
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-wake:
				}
				if err := c.captureDue(ctx, q); err != nil && ctx.Err() == nil {
					c.log.Error("capturing metrics", "cluster", q.name, "err", err)
				}
			}
		})
	}
	t := time.NewTicker(captureEvery)
	defer t.Stop()
	for {
		if _, err := c.st.EnqueueMetrics(ctx); err == nil {
			for _, wake := range wakes {
				select {
				case wake <- struct{}{}:
				default: // it has yet to start on the last one
				}
			}
		} else if ctx.Err() == nil {
			c.log.Error("capturing metrics", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// captureDue captures the due alerts of q, up to q.workers at a time, and
// returns the first store error.
func (c *Capturer) captureDue(ctx context.Context, q queue) error {
	tasks, err := q.due(ctx, captureBatch)
	if err != nil {
		return err
	}
	var g errgroup.Group
	g.SetLimit(q.workers)
	for _, t := range tasks {
		g.Go(func() error {
			if ctx.Err() != nil {
				return nil // shutting down: leave the rest due
			}
			return c.capture(ctx, q.backend, t)
		})
	}
	return g.Wait()
}

// slotQuerier sends a query once it has one of slots, which it shares with
// others. The timeout of the query starts after that.
type slotQuerier struct {
	Querier
	slots chan struct{}
}

// QueryRange implements Querier.
func (s slotQuerier) QueryRange(ctx context.Context, expr string, start, end time.Time, step time.Duration) ([]prom.Series, error) {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for a slot: %w", ctx.Err())
	}
	return s.Querier.QueryRange(ctx, expr, start, end, step)
}

func (c *Capturer) capture(ctx context.Context, q Querier, t store.MetricsTask) error {
	phase := "fire"
	var u store.MetricsUpdate
	var result string
	if t.Metrics.Status == store.MetricsPending {
		var err error
		if u, result, err = c.fire(ctx, q, t); err != nil {
			return err // store failure: leave the task untouched, no attempt is burnt
		}
	} else {
		phase = "tail"
		u, result = c.tail(ctx, q, t)
	}
	if ctx.Err() != nil {
		return nil // shutting down: leave the row due
	}
	err := c.st.SaveMetrics(ctx, t.Alert.ID, u)
	if errors.Is(err, store.ErrBadData) {
		// Every run would fail the same way, with the row first in the queue
		// again: end it. A tail leaves the graph of the fire time as it is.
		c.log.Warn("storing metrics", "alert", t.Alert.ID, "phase", phase, "err", err)
		u = store.MetricsUpdate{Status: store.MetricsFailed, Reason: "graph not stored: refused by the database", TailDone: true}
		if phase == "tail" {
			u.Status, u.Reason = t.Metrics.Status, "tail not captured: "+u.Reason
		}
		result = "failed"
		err = c.st.SaveMetrics(ctx, t.Alert.ID, u)
	}
	if err != nil {
		return err
	}
	c.m.count(t.Alert.Cluster, phase, result)
	return nil
}

// fire finds the rule and captures the points; the update and the result label are returned.
func (c *Capturer) fire(ctx context.Context, q Querier, t store.MetricsTask) (store.MetricsUpdate, string, error) {
	a := t.Alert
	cl, _ := c.cfg.Cluster(a.Cluster)
	if ns := snapshot.Namespace(a.Labels, c.cfg.Snapshot.LabelAliases); ns != "" && slices.Contains(cl.ExcludeNamespaces, ns) {
		return store.MetricsUpdate{Status: store.MetricsNoRule, Reason: snapshot.ExcludedNamespace, TailDone: true}, "no_rule", nil
	}
	if cl.Rules == nil {
		return store.MetricsUpdate{Status: store.MetricsNoRule, Reason: "no rules source", TailDone: true}, "no_rule", nil
	}
	rs, err := c.st.RulesNamed(ctx, a.Cluster, a.Alertname)
	if err != nil {
		return store.MetricsUpdate{}, "", fmt.Errorf("reading rules of alert %d: %w", a.ID, err)
	}
	m, ok, reason := rules.Find(rs, a.Labels, cl.Rules.IgnoreLabels)
	if !ok {
		u, res := c.noRule(t, len(cl.Rules.URLs), reason)
		return u, res, nil
	}
	rule := AlertRule{
		Group: m.Rule.Group, File: m.Rule.File, Name: m.Rule.Name, Expr: m.Rule.Expr, For: m.Rule.For,
		Labels: m.Rule.Labels, Annotations: m.Rule.Annotations, MatchBy: string(m.By), SeriesLabels: m.SeriesLabels,
	}
	ruleJSON, err := json.Marshal(rule)
	if err != nil {
		return c.failed(t, nil, err)
	}
	if cl.Metrics == nil || q == nil {
		return store.MetricsUpdate{Status: store.MetricsOK, Rule: ruleJSON, Reason: "no metrics source", TailDone: true}, "ok", nil
	}
	g, err := Fetch(ctx, q, rule, Windows(a.StartsAt, a.EndsAt, t.Now), t.Now)
	if errors.Is(err, ErrRefused) {
		return store.MetricsUpdate{Status: store.MetricsFailed, Rule: ruleJSON, Reason: err.Error(), TailDone: true}, "failed", nil
	}
	if err != nil {
		return c.failed(t, ruleJSON, err)
	}
	// A resolved alert past endsAt+15m: the fire windows already cover the tail.
	late := a.Status == store.StatusResolved && !t.Now.Before(a.EndsAt.Add(15*time.Minute))
	u := store.MetricsUpdate{Status: store.MetricsOK, Rule: ruleJSON, TailDone: late}
	result := "ok"
	if g.Empty() {
		u.Status, u.Reason, result = store.MetricsNoSeries, "no series matched "+g.Query, "no_series"
		return u, result, nil
	}
	if u.Fire, err = json.Marshal(g); err != nil {
		return c.failed(t, ruleJSON, err)
	}
	if late {
		u.Tail = u.Fire
	}
	return u, result, nil
}

// noRule waits for the rules poll, or gives up with reason. It decides no_rule
// only after every one of the cluster's origins was read since the row was
// enqueued (a fresh deploy or a rules outage), and a few intervals after the
// alert arrived.
func (c *Capturer) noRule(t store.MetricsTask, origins int, reason string) (store.MetricsUpdate, string) {
	unread := t.RulesRead < origins
	if t.Now.Sub(t.Alert.ReceivedAt) < rulesWaitMult*c.cfg.RulesInterval || (unread && t.Now.Sub(t.CreatedAt) < rulesReadWait) {
		return store.MetricsUpdate{Status: store.MetricsPending, RetryAfter: c.cfg.RulesInterval, Wait: true}, "wait"
	}
	if unread {
		reason = "rules source not read"
	}
	return store.MetricsUpdate{Status: store.MetricsNoRule, Reason: reason, TailDone: true}, "no_rule"
}

func (c *Capturer) tail(ctx context.Context, q Querier, t store.MetricsTask) (store.MetricsUpdate, string) {
	a, keep := t.Alert, t.Metrics
	u := store.MetricsUpdate{Status: keep.Status, Reason: keep.Reason, TailDone: true}
	var rule AlertRule
	if err := json.Unmarshal(keep.Rule, &rule); err != nil || q == nil {
		u.Reason = "tail not captured: no rule or metrics source"
		return u, "failed"
	}
	g, err := Fetch(ctx, q, rule, Windows(a.StartsAt, a.EndsAt, t.Now), t.Now)
	if errors.Is(err, ErrRefused) { // terminal, as at fire time: a "[Ni]" window grows with the tail's step
		u.Reason = "tail not captured: " + err.Error()
		return u, "failed"
	}
	if err != nil {
		fail, res := c.queryFailed(t, err)
		fail.Status = keep.Status // the tail never changes the status on failure
		if fail.TailDone {
			fail.Reason = "tail not captured: " + fail.Reason
		} else {
			fail.Reason = keep.Reason // a retry must not overwrite the fire-phase reason
		}
		return fail, res
	}
	if g.Empty() {
		return u, "no_series"
	}
	if u.Tail, err = json.Marshal(g); err != nil {
		u.Reason = fmt.Sprintf("tail not captured: %v", err)
		return u, "failed"
	}
	if keep.Status != store.MetricsOK {
		u.Reason = "" // the fire-phase reason (no series, query failed) no longer holds
	}
	u.Status = store.MetricsOK
	return u, "ok"
}

// queryFailed retries every minute and gives up after maxAttempts (counting the one that just failed).
func (c *Capturer) queryFailed(t store.MetricsTask, err error) (store.MetricsUpdate, string) {
	if t.Metrics.Attempts+1 >= maxAttempts {
		return store.MetricsUpdate{Status: store.MetricsFailed, Reason: err.Error(), TailDone: true}, "failed"
	}
	return store.MetricsUpdate{Status: t.Metrics.Status, Reason: err.Error(), RetryAfter: queryRetry}, "retry"
}

// failed is a fire-time failure. The rule is kept and the tail still runs,
// so a TSDB outage at fire time loses nothing the TSDB still holds later.
func (c *Capturer) failed(t store.MetricsTask, rule json.RawMessage, err error) (store.MetricsUpdate, string, error) {
	u, res := c.queryFailed(t, err)
	u.Rule, u.TailDone = rule, false
	return u, res, nil
}
