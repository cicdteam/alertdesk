// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package ingest

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/store"
)

var rejectReasons = []string{"status", "fingerprint", "starts_at", "state"}

// Metrics are the ingest counters and gauges.
type Metrics struct {
	received        *prometheus.CounterVec
	rejected        *prometheus.CounterVec
	trimmed         *prometheus.CounterVec
	clusterRejected *prometheus.CounterVec
	pollErrors      *prometheus.CounterVec
	pollLastSuccess *prometheus.GaugeVec
	pollDuration    *prometheus.HistogramVec
}

// NewMetrics registers the metrics and initializes every label value for
// the configured sources so the series exist before the first event.
func NewMetrics(reg prometheus.Registerer, sources []config.Source) *Metrics {
	m := &Metrics{
		received: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "alertdesk_alerts_received_total", Help: "Alerts accepted from Alertmanager.",
		}, []string{"source", "origin", "status"}),
		rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "alertdesk_alerts_rejected_total", Help: "Alerts dropped as invalid.",
		}, []string{"source", "reason"}),
		trimmed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "alertdesk_alerts_trimmed_total", Help: "Alerts stored with labels or annotations trimmed to the size limits.",
		}, []string{"source", "part"}),
		clusterRejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "alertdesk_cluster_label_rejected_total", Help: "Alerts whose cluster label is not allowed for the source.",
		}, []string{"source"}),
		pollErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "alertdesk_poll_errors_total", Help: "Failed Alertmanager polls.",
		}, []string{"source"}),
		pollLastSuccess: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "alertdesk_poll_last_success_timestamp_seconds", Help: "Unix time of the last successful poll.",
		}, []string{"source"}),
		pollDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "alertdesk_poll_duration_seconds", Help: "Duration of one poll cycle of a source.",
			Buckets: prometheus.DefBuckets,
		}, []string{"source"}),
	}
	reg.MustRegister(m.received, m.rejected, m.trimmed, m.clusterRejected, m.pollErrors, m.pollLastSuccess, m.pollDuration)
	for _, s := range sources {
		for _, o := range []store.Origin{store.OriginWebhook, store.OriginPoll} {
			for _, st := range []store.Status{store.StatusFiring, store.StatusResolved} {
				m.received.WithLabelValues(s.Name, string(o), string(st))
			}
		}
		for _, r := range rejectReasons {
			m.rejected.WithLabelValues(s.Name, r)
		}
		m.trimmed.WithLabelValues(s.Name, "labels")
		m.trimmed.WithLabelValues(s.Name, "annotations")
		m.clusterRejected.WithLabelValues(s.Name)
		m.pollErrors.WithLabelValues(s.Name)
		m.pollLastSuccess.WithLabelValues(s.Name)
		m.pollDuration.WithLabelValues(s.Name)
	}
	return m
}

// countTrimmed counts an alert of source whose labels or annotations were trimmed.
func (m *Metrics) countTrimmed(source string, labels, annotations bool) {
	if labels {
		m.trimmed.WithLabelValues(source, "labels").Inc()
	}
	if annotations {
		m.trimmed.WithLabelValues(source, "annotations").Inc()
	}
}
