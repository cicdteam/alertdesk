// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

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

// A leader brings the schema up first: the database may have been created anew
// since this process started. Without a schema it does not lead.
func TestLeadTermMigratesFirst(t *testing.T) {
	for _, tt := range []struct {
		name       string
		migrateErr error
		want       []string
	}{
		{name: "migrated", want: []string{"migrate", "job, leader 1"}},
		{name: "not migrated", migrateErr: errors.New("no database"), want: []string{"migrate"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gauge := prometheus.NewGauge(prometheus.GaugeOpts{Name: "leader"})
			var got []string
			leadTerm(context.Background(), gauge, func(context.Context) error {
				got = append(got, "migrate")
				return tt.migrateErr
			}, func(context.Context) {
				if testutil.ToFloat64(gauge) == 1 {
					got = append(got, "job, leader 1")
				}
			})
			if !slices.Equal(got, tt.want) {
				t.Errorf("leadTerm() ran %q, want %q", got, tt.want)
			}
			if v := testutil.ToFloat64(gauge); v != 0 {
				t.Errorf("leader gauge after the term = %v, want 0", v)
			}
		})
	}
}

// A job that returns by itself, as the poller does once it reaches no source,
// ends the whole term: the lock is given up only after every other job stopped.
func TestLeadTermEndsWhole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gauge := prometheus.NewGauge(prometheus.GaugeOpts{Name: "leader"})
		var stopped atomic.Int32
		sibling := func(ctx context.Context) {
			<-ctx.Done()
			time.Sleep(time.Second) // what it does last still counts as leading
			if testutil.ToFloat64(gauge) != 1 {
				t.Error("leader gauge = 0 while a job still runs, want 1")
			}
			stopped.Add(1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		begin := time.Now()
		leadTerm(ctx, gauge, func(context.Context) error { return nil }, sibling, func(context.Context) {}, sibling)
		if took := time.Since(begin); took != time.Second || stopped.Load() != 2 {
			t.Errorf("leadTerm() returned after %v with %d of 2 other jobs stopped, want 1s and both", took, stopped.Load())
		}
		if v := testutil.ToFloat64(gauge); v != 0 {
			t.Errorf("leader gauge after the term = %v, want 0", v)
		}
	})
}
