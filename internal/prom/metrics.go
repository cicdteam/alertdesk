// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package prom

import "github.com/prometheus/client_golang/prometheus"

// Metrics instruments requests to Prometheus-compatible APIs.
type Metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

// NewMetrics registers the request metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "alertdesk_prom_requests_total",
			Help: "Prometheus API requests by cluster, operation and result (ok, error, refused).",
		}, []string{"cluster", "op", "result"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "alertdesk_prom_request_duration_seconds",
			Help:    "Prometheus API request duration by cluster and operation.",
			Buckets: prometheus.DefBuckets,
		}, []string{"cluster", "op"}),
	}
	reg.MustRegister(m.requests, m.duration)
	return m
}
