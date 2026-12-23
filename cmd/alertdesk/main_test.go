// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package main

import (
	"net/http"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/config"
)

// TestServers checks that an empty metrics_listen leaves the metrics server
// out, so a deployment without monitoring opens no metrics port.
func TestServers(t *testing.T) {
	tests := []struct {
		name, metricsListen string
		want                []string
	}{
		{name: "metrics on", metricsListen: ":9090", want: []string{":8080", ":9090"}},
		{name: "metrics off", metricsListen: "", want: []string{":8080"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{Listen: ":8080", MetricsListen: tt.metricsListen}
			var got []string
			for _, s := range newServers(cfg, http.NotFoundHandler(), http.NotFoundHandler()) {
				got = append(got, s.Addr)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("newServers(metrics_listen %q) addresses mismatch (-want +got):\n%s", tt.metricsListen, diff)
			}
		})
	}
}
