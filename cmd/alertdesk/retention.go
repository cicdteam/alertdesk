// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	retentionEvery       = time.Hour
	retentionFirst       = 30 * time.Second
	retentionStepTimeout = 5 * time.Minute
)

type retentionStore interface {
	Now(ctx context.Context) (time.Time, error)
	DeleteResolvedBefore(ctx context.Context, cutoff time.Time) (int64, error)
	DeleteOrphanSnapshots(ctx context.Context, cutoff time.Time) (int64, error)
	DeleteExpiredAuth(ctx context.Context) (sessions, failures int64, err error)
	DatabaseSize(ctx context.Context) (int64, error)
}

type retentionMetrics struct {
	lastSuccess prometheus.Gauge
	deleted     *prometheus.CounterVec
	dbSize      prometheus.Gauge
}

func newRetentionMetrics(reg prometheus.Registerer) *retentionMetrics {
	m := &retentionMetrics{
		lastSuccess: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "alertdesk_cleanup_last_success_timestamp_seconds",
			Help: "When a cleanup of the database last completed every step on this replica, 0 before the first one.",
		}),
		deleted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "alertdesk_cleanup_deleted_total",
			Help: "Rows deleted by the cleanup, by kind (alerts, snapshots, sessions, login_failures).",
		}, []string{"kind"}),
		dbSize: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "alertdesk_database_size_bytes",
			Help: "Size of the database without the WAL, measured by the leader after each cleanup; 0 on the other replicas.",
		}),
	}
	for _, kind := range []string{"alerts", "snapshots", "sessions", "login_failures"} {
		m.deleted.WithLabelValues(kind)
	}
	reg.MustRegister(m.lastSuccess, m.deleted, m.dbSize)
	return m
}

// retentionLoop cleans the database up every hour until ctx ends. The first
// run comes after first.
func retentionLoop(ctx context.Context, st retentionStore, m *retentionMetrics, retention, first time.Duration) {
	defer m.dbSize.Set(0) // the next leader measures it; an old value here would outlive a smaller one there
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		runRetention(ctx, st, m, retention)
		t.Reset(retentionEvery)
	}
}

// runRetention deletes resolved alerts older than retention, the snapshots
// they leave behind, expired sessions and old login failures. Every step has
// its own time and runs whatever became of the one before, unless ctx ended.
func runRetention(ctx context.Context, st retentionStore, m *retentionMetrics, retention time.Duration) {
	start := time.Now()
	step := func(name string, run func(context.Context) (deleted int64, err error)) bool {
		if ctx.Err() != nil {
			return false
		}
		sctx, cancel := context.WithTimeout(ctx, retentionStepTimeout)
		defer cancel()
		n, err := run(sctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("cleanup step failed", "step", name, "deleted", n, "err", err)
		}
		return err == nil
	}

	var alerts, snapshots, sessions, failures int64
	var cutoff time.Time
	ok := step("clock", func(ctx context.Context) (int64, error) {
		now, err := st.Now(ctx)
		if err == nil {
			cutoff = now.Add(-retention)
		}
		return 0, err
	})
	if ok {
		alertsOK := step("alerts", func(ctx context.Context) (n int64, err error) {
			alerts, err = st.DeleteResolvedBefore(ctx, cutoff)
			return alerts, err
		})
		snapshotsOK := step("snapshots", func(ctx context.Context) (n int64, err error) {
			snapshots, err = st.DeleteOrphanSnapshots(ctx, cutoff)
			return snapshots, err
		})
		ok = alertsOK && snapshotsOK
	}
	authOK := step("auth", func(ctx context.Context) (n int64, err error) {
		sessions, failures, err = st.DeleteExpiredAuth(ctx)
		return sessions + failures, err
	})
	ok = ok && authOK

	m.deleted.WithLabelValues("alerts").Add(float64(alerts))
	m.deleted.WithLabelValues("snapshots").Add(float64(snapshots))
	m.deleted.WithLabelValues("sessions").Add(float64(sessions))
	m.deleted.WithLabelValues("login_failures").Add(float64(failures))
	if ok {
		m.lastSuccess.SetToCurrentTime()
	}
	attrs := []any{
		"ok", ok, "alerts", alerts, "snapshots", snapshots,
		"sessions", sessions, "login_failures", failures, "took", time.Since(start).String(),
	}
	if !cutoff.IsZero() {
		attrs = append(attrs, "cutoff", cutoff)
	}
	slog.Info("cleanup finished", attrs...)

	step("size", func(ctx context.Context) (int64, error) {
		size, err := st.DatabaseSize(ctx)
		if err == nil {
			m.dbSize.Set(float64(size))
		}
		return 0, err
	})
}
