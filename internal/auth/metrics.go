// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package auth

import "github.com/prometheus/client_golang/prometheus"

// Login results, the values of the result label of alertdesk_logins_total.
const (
	resultOK                 = "ok"
	resultInvalidCredentials = "invalid_credentials" //nolint:gosec // a metric label, not a credential
	resultNotInGroup         = "not_in_group"
	resultTooManyAttempts    = "too_many_attempts"
	resultLDAPUnavailable    = "ldap_unavailable"
)

// Metrics counts login outcomes.
type Metrics struct {
	logins *prometheus.CounterVec
}

// NewMetrics registers the metrics and initializes every result so the
// series exist before the first login.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{logins: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "alertdesk_logins_total", Help: "Login attempts by result.",
	}, []string{"result"})}
	reg.MustRegister(m.logins)
	for _, r := range []string{resultOK, resultInvalidCredentials, resultNotInGroup, resultTooManyAttempts, resultLDAPUnavailable} {
		m.logins.WithLabelValues(r)
	}
	return m
}
