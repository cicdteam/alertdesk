// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/cicdteam/alertdesk/internal/config"
)

type retentionStoreFake struct {
	resolved, auth int
	cancel         context.CancelFunc
}

func (f *retentionStoreFake) Now(context.Context) (time.Time, error) { return time.Now(), nil }

func (f *retentionStoreFake) DeleteResolvedBefore(context.Context, time.Time) (int64, error) {
	f.resolved++
	return 0, nil
}

func (f *retentionStoreFake) DeleteExpiredAuth(context.Context) (int64, int64, error) {
	f.auth++
	f.cancel()
	return 0, 0, nil
}

func TestRetentionPurgesAuth(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	f := &retentionStoreFake{cancel: cancel}
	retentionLoop(ctx, f, time.Hour, time.Millisecond)
	if f.resolved != 1 || f.auth != 1 {
		t.Errorf("runs: DeleteResolvedBefore=%d DeleteExpiredAuth=%d, want 1 and 1", f.resolved, f.auth)
	}
}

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
