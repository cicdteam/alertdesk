// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package ingest receives alerts from Alertmanagers and converts them to store alerts.
package ingest

import (
	"slices"

	"github.com/cicdteam/alertdesk/internal/config"
)

// ResolveCluster returns the cluster for an alert of src and whether a
// cluster label value was rejected because it is not a key of src.Clusters.
func ResolveCluster(src config.Source, labels map[string]string) (cluster string, rejected bool) {
	for _, name := range src.ClusterLabels {
		v := labels[name]
		if v == "" {
			continue
		}
		if c, ok := src.Clusters[v]; ok {
			return c, false
		}
		return src.Cluster, true
	}
	return src.Cluster, false
}

// addCluster appends the cluster of a heartbeat alert of src to clusters
// unless it is there already.
func addCluster(clusters []string, src config.Source, labels map[string]string) []string {
	if c, _ := ResolveCluster(src, labels); !slices.Contains(clusters, c) {
		return append(clusters, c)
	}
	return clusters
}

// ResolveApp returns the first non-empty value of appLabels, or "".
func ResolveApp(labels map[string]string, appLabels []string) string {
	for _, name := range appLabels {
		if v := labels[name]; v != "" {
			return v
		}
	}
	return ""
}
