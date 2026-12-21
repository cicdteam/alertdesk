// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package kube

import "github.com/prometheus/client_golang/prometheus"

// Metrics instruments Kubernetes API requests.
type Metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

// NewMetrics registers the request metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "alertdesk_kube_requests_total",
			Help: "Kubernetes API requests by cluster and HTTP status code.",
		}, []string{"cluster", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "alertdesk_kube_request_duration_seconds",
			Help:    "Kubernetes API request duration by cluster.",
			Buckets: prometheus.DefBuckets,
		}, []string{"cluster"}),
	}
	reg.MustRegister(m.requests, m.duration)
	return m
}
