// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package silence

import "github.com/prometheus/client_golang/prometheus"

var (
	actions = []string{"create", "expire", "list", "matching"}
	results = []string{"ok", "client_error", "not_found", "unavailable"}
)

// Metrics counts Alertmanager silence requests.
type Metrics struct {
	requests *prometheus.CounterVec
}

// NewMetrics registers alertdesk_silence_requests_total{action,result} and
// initializes every label pair.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{requests: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "alertdesk_silence_requests_total", Help: "Requests to Alertmanager about silences.",
	}, []string{"action", "result"})}
	reg.MustRegister(m.requests)
	for _, a := range actions {
		for _, r := range results {
			m.requests.WithLabelValues(a, r)
		}
	}
	return m
}
