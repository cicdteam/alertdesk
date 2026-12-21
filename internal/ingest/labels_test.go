// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package ingest

import (
	"testing"

	"github.com/cicdteam/alertdesk/internal/config"
)

func TestResolveCluster(t *testing.T) {
	multi := config.Source{
		Name:          "dev",
		Cluster:       "dev",
		Clusters:      map[string]string{"prod-1": "prod-1", "prod-2-dc1": "prod-2"},
		ClusterLabels: []string{"cluster"},
	}
	plain := config.Source{Name: "dev", Cluster: "dev", Clusters: map[string]string{"dev": "dev"}}
	tests := []struct {
		name         string
		src          config.Source
		labels       map[string]string
		want         string
		wantRejected bool
	}{
		{"no cluster_labels ignores label", plain, map[string]string{"cluster": "prod-9"}, "dev", false},
		{"key maps to differing cluster", multi, map[string]string{"cluster": "prod-2-dc1"}, "prod-2", false},
		{"value of mapping is not a key", multi, map[string]string{"cluster": "prod-2"}, "dev", true},
		{"unknown cluster", multi, map[string]string{"cluster": "prod-9"}, "dev", true},
		{"empty value", multi, map[string]string{"cluster": ""}, "dev", false},
		{"missing label", multi, map[string]string{}, "dev", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, rejected := ResolveCluster(tt.src, tt.labels)
			if got != tt.want || rejected != tt.wantRejected {
				t.Errorf("ResolveCluster() = (%q, %v), want (%q, %v)", got, rejected, tt.want, tt.wantRejected)
			}
		})
	}
}

func TestResolveApp(t *testing.T) {
	appLabels := []string{"app_kubernetes_io_name", "app", "deployment"}
	tests := []struct {
		name   string
		labels map[string]string
		want   string
	}{
		{"first wins", map[string]string{"app": "b", "app_kubernetes_io_name": "a"}, "a"},
		{"skips empty", map[string]string{"app_kubernetes_io_name": "", "deployment": "d"}, "d"},
		{"none", map[string]string{"x": "y"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ResolveApp(tt.labels, appLabels); got != tt.want {
				t.Errorf("ResolveApp() = %q, want %q", got, tt.want)
			}
		})
	}
}
