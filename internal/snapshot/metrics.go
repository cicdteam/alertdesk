// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package snapshot

import "github.com/prometheus/client_golang/prometheus"

// Metrics instruments the snapshot runner.
type Metrics struct {
	snapshots *prometheus.CounterVec
	duration  *prometheus.HistogramVec
	queue     prometheus.Gauge
}

// NewMetrics registers the runner metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		snapshots: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "alertdesk_snapshots_total",
			Help: "Processed snapshot jobs by cluster and status (including shared, skipped and retry).",
		}, []string{"cluster", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "alertdesk_snapshot_duration_seconds",
			Help:    "Duration of snapshots that contacted the cluster.",
			Buckets: prometheus.DefBuckets,
		}, []string{"cluster"}),
		queue: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "alertdesk_snapshot_queue_length",
			Help: "Snapshot jobs waiting for a worker.",
		}),
	}
	reg.MustRegister(m.snapshots, m.duration, m.queue)
	return m
}
