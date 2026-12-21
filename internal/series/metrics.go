// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import "github.com/prometheus/client_golang/prometheus"

// Metrics instruments the capturer.
type Metrics struct {
	captures *prometheus.CounterVec
}

// NewMetrics registers the capturer metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{captures: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "alertdesk_metrics_captures_total",
		Help: "Metrics captures by cluster, phase (fire, tail) and result (ok, no_rule, no_series, wait, retry, failed).",
	}, []string{"cluster", "phase", "result"})}
	reg.MustRegister(m.captures)
	return m
}

func (m *Metrics) count(cluster, phase, result string) {
	if m != nil {
		m.captures.WithLabelValues(cluster, phase, result).Inc()
	}
}
