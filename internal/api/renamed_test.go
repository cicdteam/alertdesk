// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cicdteam/alertdesk/internal/api"
	"github.com/cicdteam/alertdesk/internal/config"
	"github.com/cicdteam/alertdesk/internal/series"
	"github.com/cicdteam/alertdesk/internal/snapshot"
)

// renamedServer serves r with the clusters prod-1, which excludes kube-system,
// and prod-2, which excludes billing; prod-3 is only a source's.
func renamedServer(r *readerFake, src api.LogSource, qs map[string]series.Querier) func(path string) map[string]any {
	cfg := logsConfig()
	cfg.Clusters = append(cfg.Clusters, config.Cluster{Name: "prod-2", ExcludeNamespaces: []string{"billing"}})
	cfg.Snapshot.Overrides = true
	cfg.Sources = []config.Source{{Name: "am", Cluster: "prod-1", Clusters: map[string]string{"three": "prod-3"}}}
	mux := http.NewServeMux()
	api.Register(mux, cfg, r, api.Deps{Logs: src, Queriers: qs})
	return func(path string) map[string]any {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m) // nil fails the test
		return m
	}
}

// The alert follows its cluster to a new name, its snapshot keeps the old one:
// logs and pod resources are then read of the alert's cluster. A name that the
// config has, in clusters or only at a source, is the snapshot's own.
func TestSnapshotOfRenamedCluster(t *testing.T) {
	for _, tc := range []struct{ snapshot, want string }{
		{snapshot: "old-1", want: "prod-1"},
		{snapshot: "prod-1", want: "prod-1"},
		{snapshot: "prod-2", want: "prod-2"},
		{snapshot: "prod-3", want: "prod-3"},
	} {
		t.Run(tc.snapshot, func(t *testing.T) {
			r := resourcesReader(t, shopDoc(podView("api-1", false)), map[string]string{"namespace": "shop", "deployment": "api"})
			r.setClusters("prod-1", tc.snapshot)
			src := &logSourceStub{}
			stubs := map[string]*resourcesQuerierStub{}
			qs := map[string]series.Querier{}
			for _, name := range []string{"prod-1", "prod-2", "prod-3"} {
				stubs[name] = &resourcesQuerierStub{series: containerSeries("api-1/app")}
				qs[name] = stubs[name]
			}
			get := renamedServer(r, src, qs)
			if m := get("/api/v1/alerts/5/logs"); m["status"] != "ok" || len(src.logsQ) != 1 || src.logsQ[0].Cluster != tc.want {
				t.Errorf("logs = %v after the queries %+v, want ok after one of %s", m["status"], src.logsQ, tc.want)
			}
			if m := get("/api/v1/alerts/5/resources"); m["status"] != "ok" {
				t.Errorf("resources = %v, want ok", m)
			}
			for name, q := range stubs {
				if asked := len(q.exprs) > 0; asked != (name == tc.want) {
					t.Errorf("resources asked the backend of %s = %t, want only %s asked", name, asked, tc.want)
				}
			}
		})
	}
}

// An alert that alertdesk_cluster moved to a cluster renamed since is not about
// the cluster of its source: nothing is read there under the snapshot's pods.
func TestSnapshotOfRenamedOverride(t *testing.T) {
	doc := shopDoc(podView("api-1", false))
	doc.Target.Kind, doc.Target.Name = "service", "api"
	doc.Target.Reporter = &snapshot.ReporterView{Namespace: "ingress-nginx", Pod: "controller-1", Container: "controller"}
	for _, tc := range []struct {
		override string
		want     string // the cluster of the logs
		status   string // of the resources
	}{
		{override: "old-2", want: "old-2", status: "not_configured"},
		{override: "old-3", want: "prod-1", status: "ok"}, // gone before the snapshot, which is then of the alert's cluster
		{override: "", want: "prod-1", status: "ok"},
	} {
		t.Run(tc.override, func(t *testing.T) {
			r := resourcesReader(t, doc, map[string]string{"namespace": "shop", "deployment": "api", "alertdesk_cluster": tc.override})
			r.setClusters("prod-1", "old-2")
			src, q := &logSourceStub{}, &resourcesQuerierStub{series: containerSeries("api-1/app")}
			get := renamedServer(r, src, map[string]series.Querier{"prod-1": q})
			get("/api/v1/alerts/5/logs")
			if len(src.logsQ) != 1 || src.logsQ[0].Cluster != tc.want {
				t.Errorf("log queries = %+v, want one of %s", src.logsQ, tc.want)
			}
			if len(src.accessQ) != 1 || src.accessQ[0].Cluster != tc.want {
				t.Errorf("access log queries = %+v, want one of %s", src.accessQ, tc.want)
			}
			if m := get("/api/v1/alerts/5/resources"); m["status"] != tc.status || (len(q.exprs) > 0) != (tc.status == "ok") {
				t.Errorf("resources = %v after %d queries of prod-1, want %s", m["status"], len(q.exprs), tc.status)
			}
		})
	}
}

// Without pods in the snapshot the logs go by the labels, still of the cluster
// the snapshot is of, and not of a namespace that any cluster excludes.
func TestLogsOfRenamedOverrideWithoutPods(t *testing.T) {
	skipped := snapshot.SkippedDocument("no Kubernetes access configured")
	reported := skipped
	reported.Target = snapshot.TargetView{
		Kind: "service", Namespace: "shop", Name: "api",
		Reporter: &snapshot.ReporterView{Namespace: "ingress-nginx", Pod: "controller-1", Container: "controller"},
	}
	for _, tc := range []struct {
		name         string
		doc          snapshot.Document
		labels       map[string]string
		noSnapshot   bool
		logs, access string // the cluster asked, if any
	}{
		{name: "pod", doc: skipped, labels: map[string]string{"namespace": "shop", "pod": "api-1"}, logs: "old-2"},
		{name: "excluded", doc: skipped, labels: map[string]string{"namespace": "billing", "pod": "db-1"}},
		{name: "no pod", doc: reported, labels: map[string]string{"namespace": "shop"}, access: "old-2"},
		{name: "no snapshot", labels: map[string]string{"namespace": "shop", "pod": "api-1"}, noSnapshot: true, logs: "prod-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.labels["alertdesk_cluster"] = "old-2"
			r := resourcesReader(t, tc.doc, tc.labels)
			r.setClusters("prod-1", "old-2")
			if tc.noSnapshot {
				r.view.Snapshot = nil
			}
			src := &logSourceStub{}
			renamedServer(r, src, nil)("/api/v1/alerts/5/logs")
			var logs, access string
			for _, q := range src.logsQ {
				logs += q.Cluster
			}
			for _, q := range src.accessQ {
				access += q.Cluster
			}
			if logs != tc.logs || access != tc.access {
				t.Errorf("asked for logs of %q and access logs of %q, want %q and %q", logs, access, tc.logs, tc.access)
			}
		})
	}
}

// What is stored under a gone name may be of any cluster, so what any of them
// excludes stays hidden, though the alert's cluster does not exclude it.
func TestRenamedClusterStaysExcluded(t *testing.T) {
	pod := withContainers(podView("db-1", true), "app")
	pod.Namespace = "billing"
	whole := shopDoc(pod)
	whole.Target = snapshot.TargetView{Kind: "pod", Namespace: "billing", Name: "db-1"}
	for name, doc := range map[string]snapshot.Document{
		"in the snapshot": whole,
		"by the labels":   snapshot.SkippedDocument("policy"), // tells no namespace
	} {
		t.Run(name, func(t *testing.T) {
			r := resourcesReader(t, doc, map[string]string{"namespace": "billing", "pod": "db-1"})
			r.setClusters("prod-1", "old-2")
			r.alert.EndsAt = graphNow
			r.resources = storedRow(t, graphNow.AddDate(1, 0, 0))
			q := &resourcesQuerierStub{series: containerSeries("db-1/app")}
			m := renamedServer(r, nil, map[string]series.Querier{"prod-1": q})("/api/v1/alerts/5/resources")
			if m["status"] != "no_target" || m["lines"] != nil || len(q.exprs) != 0 {
				t.Errorf("resources = %v after %d queries, want no_target after none", m, len(q.exprs))
			}
		})
	}
}
