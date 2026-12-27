// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/rules"
	"github.com/cicdteam/alertdesk/internal/snapshot"
	"github.com/cicdteam/alertdesk/internal/store"
)

const (
	captureEvery   = 15 * time.Second
	captureBatch   = 50
	captureWorkers = 4
	maxAttempts    = 10
	queryRetry     = time.Minute
	rulesWaitMult  = 3         // wait this many rules intervals for the poll to see a new alert
	rulesReadWait  = time.Hour // longest wait for every rules origin to be read after enqueue
)

// Store is the part of store.Store the capturer uses.
type Store interface {
	EnqueueMetrics(ctx context.Context) (int, error)
	DueMetrics(ctx context.Context, limit int) ([]store.MetricsTask, error)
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

// Run captures every 15s until ctx is done.
func (c *Capturer) Run(ctx context.Context) {
	t := time.NewTicker(captureEvery)
	defer t.Stop()
	for {
		if err := c.RunOnce(ctx); err != nil && ctx.Err() == nil {
			c.log.Error("capturing metrics", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce enqueues new alerts and captures the due ones. It returns the first
// store error; a query error for one alert never fails the run.
func (c *Capturer) RunOnce(ctx context.Context) error {
	if _, err := c.st.EnqueueMetrics(ctx); err != nil {
		return err
	}
	tasks, err := c.st.DueMetrics(ctx, captureBatch)
	if err != nil {
		return err
	}
	var g errgroup.Group
	g.SetLimit(captureWorkers)
	for _, t := range tasks {
		g.Go(func() error { return c.capture(ctx, t) })
	}
	return g.Wait()
}

func (c *Capturer) capture(ctx context.Context, t store.MetricsTask) error {
	phase := "fire"
	var u store.MetricsUpdate
	var result string
	if t.Metrics.Status == store.MetricsPending {
		var err error
		if u, result, err = c.fire(ctx, t); err != nil {
			return err // store failure: leave the task untouched, no attempt is burnt
		}
	} else {
		phase = "tail"
		u, result = c.tail(ctx, t)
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
func (c *Capturer) fire(ctx context.Context, t store.MetricsTask) (store.MetricsUpdate, string, error) {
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
	q := c.q[a.Cluster]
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

func (c *Capturer) tail(ctx context.Context, t store.MetricsTask) (store.MetricsUpdate, string) {
	a, keep := t.Alert, t.Metrics
	u := store.MetricsUpdate{Status: keep.Status, Reason: keep.Reason, TailDone: true}
	var rule AlertRule
	q := c.q[a.Cluster]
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
